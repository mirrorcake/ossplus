package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/practigo/aliyun"
	"github.com/practigo/aliyun/sts"

	"github.com/mirrorcake/ossplus"
)

var version = "" // build-time injected, see Makefile

var (
	verOnly = flag.Bool("v", false, "show version")

	// useCache  = flag.Bool("l", true, "use cache for STS token")
	cacheFor  = flag.Int64("l", 7200, "maximum STS cache age in seconds, -1 disables caching")
	cacheFile = flag.String("z", ".stscache", "STS token cache file")

	endpoint = flag.String("e", "", "OSS endpoint")
	id       = flag.String("i", "", "OSS/STS AK id")
	secret   = flag.String("k", "", "OSS/STS AK secret")
	token    = flag.String("t", "", "STS security token")
	uid      = flag.String("u", "", "STS user ID")
	stsRole  = flag.String("role", "", "STS role name or full role ARN")
	stsHost  = flag.String("s", "", "STS host")
	cfgFile  = flag.String("c", "", "AKs config file")

	mode   = flag.String("m", "json", "input mode: json, m3u8, csv, concat, or sts")
	output = flag.String("o", "", "output filename, required for m3u8, csv, and concat")
	tFile  = flag.String("b", "", "temp file for two-phase (media) download, default {output}.temp")

	toSign   = flag.Int("n", 0, "number of segments to sign, -1 for all, default 0 not sign")
	duration = flag.Int64("d", 3600, "sign duration in seconds")

	segmentRange = flag.String("r", "", "m3u8 range to download, in the format of startIdx:endIdx, default all")

	reportFile = flag.String("w", "", "write JSON report to this file, default to stdout")

	maxPara = flag.Int("x", 200, "max parallel routines of loading")
)

var errWriter io.WriteCloser

type configSet struct {
	ID       string `json:"id"`
	Secret   string `json:"secret"`
	Endpoint string `json:"endpoint"`
	Token    string `json:"token"`   // non-sts only
	UID      string `json:"user_id"` // sts only
	Role     string `json:"role"`    // sts only
}

type config struct {
	configSet // embedded for OSS

	STS configSet `json:"sts"`
}

type mediaOption struct {
	TempFile string `json:"temp"`

	ToSign int   `json:"to_sign"`
	Dur    int64 `json:"dur"`

	ROI *IdxRange `json:"roi"`

	GetCRC bool `json:"crc"` // default false
}

type payloads struct {
	Type  string        `json:"type"`
	Value ossplus.Loads `json:"value"`
	// Master ossplus.OSSPair `json:"master"` // so far master only for download

	Options mediaOption `json:"options"`
}

type report struct {
	Code      int    `json:"code"`
	ErrMsg    string `json:"err_msg"`
	ErrDetail string `json:"err_detail"`
	// new
	STS *sts.Credentials `json:"sts,omitempty"`
	// any data
	Data json.RawMessage `json:"data,omitempty"`
}

func writeReport(r report) {
	bs, _ := json.Marshal(r)
	fmt.Fprintln(errWriter, string(bs))
}

func panicErr(err error) {
	if err != nil {
		if errWriter != nil {
			writeReport(report{
				Code:   1,
				ErrMsg: err.Error(),
			})
			os.Exit(1)
		}
		panic(err)
	}
}

func loadJSON(filename string, v interface{}) error {
	bs, err := os.ReadFile(filename)
	if err != nil {
		return err
	}
	return json.Unmarshal(bs, v)
}

func signM3U8(l ossplus.Loader, pl payloads) (err error) {
	if len(pl.Value.Data) != 1 {
		return errors.New("expected one playlist object")
	}
	p := pl.Value.Data[0]
	final := p.Local
	tmp := pl.Options.TempFile
	if tmp == "" {
		tmp = final + ".temp"
	}
	if err = validateMediaInput(p, tmp); err != nil {
		return
	}
	p.Local = tmp

	// load playlist
	if err = l.Load(context.TODO(), ossplus.Loads{
		Direction: ossplus.Downloads,
		Data:      []ossplus.OSSPair{p},
	}); err != nil {
		return
	}

	// sign segs
	playlist, err := SignM3U8(l, p, pl.Options.ToSign, pl.Options.Dur)
	if err != nil {
		return
	}
	var buf bytes.Buffer
	if err = playlist.MarshalToWithErr(&buf); err != nil {
		return
	}
	return ossplus.CacheToFile(final, buf.Bytes())

}

func downloadM3U8(l ossplus.Loader, pl payloads) (err error) {
	if len(pl.Value.Data) != 1 {
		return errors.New("expected one playlist object")
	}
	p := pl.Value.Data[0]
	final := p.Local
	tmp := pl.Options.TempFile
	if tmp == "" {
		tmp = final + ".temp"
	}
	if err = validateMediaInput(p, tmp); err != nil {
		return
	}
	p.Local = tmp

	// load playlist
	if err = l.Load(context.TODO(), ossplus.Loads{
		Direction: ossplus.Downloads,
		Data:      []ossplus.OSSPair{p},
	}); err != nil {
		return
	}

	// load ts
	playlist, loads, err := GetM3U8Loads(p, filepath.Dir(tmp), pl.Options.ROI) // playlist负责生成新的m3u8文件，loads负责将m3u8文件里的ts文件加载到本地
	if err != nil {
		return
	}
	if err = validateMediaPaths(final, tmp, loads); err != nil {
		return
	}
	if err = l.Load(context.TODO(), loads); err != nil {
		return
	}
	var buf bytes.Buffer
	if err = playlist.MarshalToWithErr(&buf); err != nil {
		return
	}
	return ossplus.CacheToFile(final, buf.Bytes())

}

func downloadMP4CSV(l ossplus.Loader, pl payloads, toConcat bool) error {
	if len(pl.Value.Data) != 1 {
		return errors.New("expected one segment CSV object")
	}
	src := pl.Value.Data[0]
	if src.Bucket == "" || src.Obj == "" || src.Local == "" {
		return errors.New("segment CSV requires bucket, obj and local")
	}
	output := src.Local
	src.Local = pl.Options.TempFile
	if src.Local == "" {
		src.Local = output + ".temp"
	}
	if err := validateMediaInput(ossplus.OSSPair{Bucket: src.Bucket, Obj: src.Obj, Local: output}, src.Local); err != nil {
		return err
	}
	ctx := context.Background()
	if err := l.Load(ctx, ossplus.Loads{
		Direction: ossplus.Downloads,
		Data:      []ossplus.OSSPair{src},
	}); err != nil {
		return err
	}

	f, err := os.Open(src.Local)
	if err != nil {
		return err
	}
	defer f.Close()
	list, loads, err := GetMP4Loads(f, src, filepath.Dir(src.Local), toConcat)
	if err != nil {
		return err
	}
	if err := validateMediaPaths(output, src.Local, loads); err != nil {
		return err
	}
	if err := l.Load(ctx, loads); err != nil {
		return err
	}
	return ossplus.CacheToFile(output, []byte(list))
}

func main() {
	flag.Parse()

	if *verOnly {
		fmt.Println(version)
		return // exit(0)
	}

	if *reportFile != "" {
		rf, err := os.Create(*reportFile)
		if err != nil {
			errWriter = os.Stdout
			panicErr(err)
		} else {
			errWriter = rf
			defer rf.Close()
		}
	} else {
		errWriter = os.Stdout
	}

	useSTS := *uid != ""

	var cfg config
	if *cfgFile != "" {
		log.Println("load config file:", *cfgFile)
		panicErr(loadJSON(*cfgFile, &cfg))
		if *endpoint != "" {
			cfg.Endpoint = *endpoint
		}
		if *stsRole != "" {
			cfg.STS.Role = *stsRole
		}
		if useSTS {
			cfg.STS.UID = *uid
		}
	} else {
		cfg.Endpoint = *endpoint // -e is always for OSS endpoint
		if useSTS {
			cfg.STS.Endpoint = *stsHost
			cfg.STS.ID = *id
			cfg.STS.Secret = *secret
			cfg.STS.UID = *uid
			cfg.STS.Role = *stsRole
		} else {
			cfg.ID = *id
			cfg.Secret = *secret
			cfg.Token = *token
		}
	}

	if cfg.Endpoint != "" && !strings.Contains(cfg.Endpoint, "://") {
		cfg.Endpoint = "https://" + cfg.Endpoint
	}
	if useSTS {
		if cfg.STS.Endpoint == "" {
			cfg.STS.Endpoint = "https://sts.aliyuncs.com"
		}
		if !strings.Contains(cfg.STS.Endpoint, "://") {
			cfg.STS.Endpoint = "https://" + cfg.STS.Endpoint
		}
		u, err := url.Parse(cfg.STS.Endpoint)
		panicErr(err)
		if u.Scheme != "https" || u.Host == "" {
			panicErr(errors.New("STS endpoint must use HTTPS"))
		}
	}
	// check
	if !useSTS && (cfg.Endpoint == "" || cfg.ID == "" || cfg.Secret == "") {
		panicErr(errors.New("missing AK"))
	}
	if useSTS {
		if cfg.STS.Endpoint == "" || cfg.STS.ID == "" || cfg.STS.Secret == "" || cfg.STS.UID == "" {
			panicErr(errors.New("missing STS AK"))
		}
		// if cfg.STS.UID != *uid {
		// 	panicErr(errors.New("mis-match uid with config"))
		// }
		if *mode != "sts" && cfg.Endpoint == "" {
			panicErr(errors.New("missing OSS endpoint, set with -e"))
		}
		if cfg.STS.Role == "" {
			panicErr(errors.New("missing STS role in config"))
		}
		roleARN := cfg.STS.Role
		if !strings.HasPrefix(roleARN, "acs:") {
			roleARN = sts.GetRoleArn(*uid, cfg.STS.Role)
		}
		cacheKeyBytes, _ := json.Marshal([]string{*uid, roleARN, cfg.STS.Endpoint, cfg.STS.ID})
		cacheKey := string(cacheKeyBytes)
		doRequest := true
		var (
			cred sts.Credentials
			err  error
		)
		if *cacheFile != "" && !filepath.IsAbs(*cacheFile) {
			dir, err := os.UserCacheDir()
			panicErr(err)
			dir = filepath.Join(dir, "ossplus")
			panicErr(os.MkdirAll(dir, 0700))
			*cacheFile = filepath.Join(dir, *cacheFile)
		}

		useSTSCache := *cacheFor > 0 && *cacheFile != ""
		if useSTSCache {
			cacheBuffer := time.Duration(*cacheFor) * time.Second
			cred, err = ossplus.LoadCredFromCache(*cacheFile, cacheBuffer, cacheKey)
			if err != nil {
				log.Println("fail to load STS from cache:", err)
			} else {
				log.Println("sts token loaded from file", *cacheFile)
				doRequest = false
			}
		}
		if doRequest {
			// get STS
			cl := &http.Client{Timeout: 5 * time.Second}
			param := &sts.AssumeRoleParam{
				RoleArn:         roleARN,
				RoleSessionName: "ossplus", // TODO: so far fixed
				UID:             *uid,
			}
			log.Println("request STS from", cfg.STS.Endpoint)
			cred, err = ossplus.GetServiceSTS(cl, aliyun.NewAccessKey(cfg.STS.ID, cfg.STS.Secret), cfg.STS.Endpoint, param, ossplus.STSDefaultDuration, ossplus.STSRetries)
			panicErr(err)
			if useSTSCache {
				err = ossplus.UpdateCredToCache(*cacheFile, cred, cacheKey)
				log.Println("cache credential to cache for", *uid, err)
			}
		}
		if *mode == "sts" {
			log.Printf("get STS only")
			writeReport(report{
				ErrMsg: "success",
				STS:    &cred,
			})
			return
		}
		log.Println("STS credentials ready")
		// else
		cfg.ID = cred.AccessKeyID
		cfg.Secret = cred.AccessKeySecret
		cfg.Token = cred.SecurityToken
	}

	var opts []ossplus.LoaderOption
	if cfg.Token != "" {
		opts = append(opts, ossplus.WithToken(cfg.Token))
	}
	if *maxPara > 0 {
		log.Println("set max-parallel to", *maxPara)
		opts = append(opts, ossplus.SetMaxParallel(*maxPara))
	}
	// log.Printf("%+#v\n", cfg) // debug only
	ld, err := ossplus.NewLoader(cfg.ID, cfg.Secret, cfg.Endpoint, opts...)
	panicErr(err)

	mime.AddExtensionType(".ts", "video/mp2t")

	var pl payloads
	switch *mode {
	case ossplus.LoadTypeJSON:
		jsonFile := flag.Arg(0) // json filename or json data itself
		if !strings.HasSuffix(jsonFile, ".json") {
			var jsonData []byte
			if jsonFile == "-" {
				// read from stdin
				jsonData, err = io.ReadAll(os.Stdin)
				panicErr(err)
				log.Println("payload read from stdin")
			} else {
				jsonData = []byte(jsonFile)
			}
			if json.Valid(jsonData) {
				panicErr(json.Unmarshal(jsonData, &pl))
				break
			}
		}
		log.Println("parse input JSON:", jsonFile)
		panicErr(loadJSON(jsonFile, &pl))
	case ossplus.LoadTypeM3U8, ossplus.LoadTypeMP4CSV, ossplus.LoadTypeConcat:
		if *output == "" {
			panicErr(fmt.Errorf("must set output for %s mode", *mode))
		}
		indexURI := flag.Arg(0)
		log.Printf("download %s to %s", indexURI, *output)
		tri, err := ossplus.ParseOSSURL(indexURI, *mode)
		panicErr(err)
		if tri.Host != "" && tri.Host != strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(cfg.Endpoint, "https://"), "http://"), "/") {
			panicErr(errors.New("mismatch endpoint"))
		}
		pl.Type = *mode
		pl.Value.Direction = ossplus.Downloads // only download supported now
		pl.Value.Data = []ossplus.OSSPair{
			{
				Bucket: tri.Bucket,
				Obj:    tri.Object,
				Local:  *output,
			},
		}
		pl.Options = mediaOption{
			TempFile: *tFile,
			ToSign:   *toSign,
			Dur:      *duration,
			ROI:      RangeFromStr(*segmentRange),
		}
	default:
		panicErr(errors.New("unsupported mode " + *mode))
	}

	var result json.RawMessage

	switch pl.Type {
	case ossplus.LoadTypeJSON:
		if pl.Options.GetCRC {
			log.Println("load with get_crc")
			loadResults, err := ld.LoadWithData(context.TODO(), pl.Value, ossplus.GetCRC)
			panicErr(err)
			result, err = json.Marshal(loadResults)
			panicErr(err)
		} else {
			panicErr(ld.Load(context.TODO(), pl.Value))
		}
	case ossplus.LoadTypeM3U8:
		if pl.Options.ToSign != 0 {
			panicErr(signM3U8(ld, pl))
		} else {
			// roi := RangeFromStr(*segmentRange)
			panicErr(downloadM3U8(ld, pl))
		}
	case ossplus.LoadTypeMP4CSV, ossplus.LoadTypeConcat:
		panicErr(downloadMP4CSV(ld, pl, pl.Type == ossplus.LoadTypeConcat))
	default:
		panicErr(errors.New("unsupported load type " + pl.Type))
	}

	log.Println("successfully loaded")

	writeReport(report{
		ErrMsg: "success",
		Data:   result,
	})
}

// validateMediaPaths prevents indexes and segments from overwriting each other.
func validateMediaPaths(output, temp string, loads ossplus.Loads) error {
	paths := map[string]bool{}
	for _, p := range []string{output, temp} {
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		paths[strings.ToLower(abs)] = true
	}
	for _, p := range loads.Data {
		abs, err := filepath.Abs(p.Local)
		if err != nil {
			return err
		}
		key := strings.ToLower(abs)
		if paths[key] {
			return fmt.Errorf("conflicting media path %q", p.Local)
		}
		paths[key] = true
	}
	return nil
}
func validateMediaInput(p ossplus.OSSPair, temp string) error {
	if p.Bucket == "" || p.Obj == "" || p.Local == "" {
		return errors.New("media requires bucket, obj and local")
	}
	a, err := filepath.Abs(p.Local)
	if err != nil {
		return err
	}
	b, err := filepath.Abs(temp)
	if err != nil {
		return err
	}
	if strings.EqualFold(a, b) {
		return errors.New("output and temporary index must differ")
	}
	return nil
}
