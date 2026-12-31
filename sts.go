package ossplus

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/practigo/aliyun"
	"github.com/practigo/aliyun/sts"
)

// An api provides the common parts for a STS API.
type api struct {
	v url.Values
	// embedded
	aliyun.Base
}

func (api) Version() string {
	return "2015-04-01"
}

func (a *api) Param() url.Values {
	return a.v
}

// STS const
const (
	STSDefaultDuration = 3600

	STSRetries = 5
)

// AssumeRoleWithIdentityAPI is retained as a compatibility name for standard AssumeRole.
func AssumeRoleWithIdentityAPI(r *sts.AssumeRoleParam, dur int64) aliyun.API {
	a := &api{v: url.Values{}}

	// api-specific mandotory params
	a.v.Add("Action", "AssumeRole")
	a.v.Add("RoleArn", r.RoleArn)
	a.v.Add("RoleSessionName", r.RoleSessionName)

	// optional
	if r.Policy != "" {
		a.v.Add("Policy", r.Policy)
	}
	if dur >= 900 && dur <= 43200 {
		a.v.Add("DurationSeconds", strconv.FormatInt(dur, 10))
	}

	return a
}

// GetServiceSTS sends a standard AssumeRole request.
func GetServiceSTS(cl *http.Client, s aliyun.Signer, host string, r *sts.AssumeRoleParam, dur int64, retries int) (cred sts.Credentials, err error) {
	u, e := url.Parse(host)
	if e != nil || u.Scheme != "https" || u.Host == "" {
		return cred, errors.New("STS endpoint must use HTTPS")
	}
	if cl == nil {
		cl = &http.Client{Timeout: 5 * time.Second}
	}
	if r == nil || r.RoleArn == "" || r.RoleSessionName == "" {
		return cred, errors.New("role ARN and session name are required")
	}
	if dur < 900 || dur > 43200 {
		return cred, errors.New("STS duration must be between 900 and 43200 seconds")
	}
	if retries < 1 {
		return cred, errors.New("retries must be positive")
	}
	api := AssumeRoleWithIdentityAPI(r, dur)
	for i := 0; i < retries; i++ {
		var resp sts.AssumeRoleResponse
		if err = aliyun.Get(cl, s, api, host, &resp); err == nil {
			cred = resp.Cred
			if cred.AccessKeyID == "" || cred.AccessKeySecret == "" || cred.SecurityToken == "" || !cred.Expiration.After(time.Now()) {
				return cred, errors.New("STS returned invalid credentials")
			}
			break
		}
		if i+1 < retries {
			time.Sleep(time.Duration(i+1) * time.Second)
		}
	}
	return
}

// LoadJSON loads a JSON file.
func LoadJSON(filename string, v interface{}) error {
	bs, err := os.ReadFile(filename)
	if err != nil {
		return err
	}
	return json.Unmarshal(bs, v)
}

type credCache struct {
	Created map[string]time.Time       `json:"created"`
	Data    map[string]sts.Credentials `json:"data"`
}

// LoadCredFromCache loads the STS cache.
func LoadCredFromCache(filename string, buffer time.Duration, uid string) (sts.Credentials, error) {
	var cache credCache
	err := LoadJSON(filename, &cache)
	if err != nil {
		return sts.Credentials{}, err
	}
	if cred, ok := cache.Data[uid]; ok {
		created, recorded := cache.Created[uid]
		if recorded && buffer > 0 && time.Since(created) < buffer && time.Now().Add(30*time.Second).Before(cred.Expiration) {
			return cred, nil
		}
		return sts.Credentials{}, errors.New("cached credentials expired or too old")
	}
	return sts.Credentials{}, errors.New("no cached credentials for this identity")
}

// CacheToFile writes the content bs to a file in an atomic mv way.
func CacheToFile(filename string, bs []byte) error {
	f, err := os.CreateTemp(filepath.Dir(filename), ".ossplus-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if _, err = f.Write(bs); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(name, filename)
}

var cacheMu sync.Mutex

// UpdateCredToCache loads the credCache from the cache file and update one uid.
func UpdateCredToCache(filename string, cred sts.Credentials, uid string) error {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	lock := filename + ".lock"
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := os.Mkdir(lock, 0700)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) || time.Now().After(deadline) {
			return fmt.Errorf("cache lock: %w", err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	defer os.Remove(lock)
	var cache credCache
	err := LoadJSON(filename, &cache)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		// else ok
		cache.Data = make(map[string]sts.Credentials)
	}
	if cache.Data == nil {
		cache.Data = make(map[string]sts.Credentials)
	}
	if cache.Created == nil {
		cache.Created = make(map[string]time.Time)
	}
	cache.Created[uid] = time.Now()
	cache.Data[uid] = cred
	bs, err := json.Marshal(cache)
	if err != nil {
		return err
	}
	return CacheToFile(filename, bs)
}
