package ossplus

import (
	"fmt"
	"mime"
	"net/url"
	"os"
	"strings"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
)

const ossEndpointSuffix = "-internal"

// InternalizeEndpoint makes an endpoint to its internal counterpart.
func InternalizeEndpoint(v string) string {
	ps := strings.Split(v, ".")
	if len(ps) == 3 &&
		ps[1] == "aliyuncs" &&
		ps[2] == "com" &&
		!strings.HasSuffix(ps[0], ossEndpointSuffix) {
		ps[0] += ossEndpointSuffix
		return strings.Join(ps, ".")
	}
	return v
}

// FixOSSMimeTypeForTS fixes the OS mime bug the more elegent way,
// instead of if filepath.Ext(file) == ".ts"
// bucket.PutObjectFromFile(object, file, oss.ContentType("video/mp2t"))
// Should be called in init() once.
func FixOSSMimeTypeForTS() {
	mime.AddExtensionType(".ts", "video/mp2t")
}

// OSSTriple is the host, bucket and object.
type OSSTriple struct {
	Host   string `json:"host"`
	Bucket string `json:"bucket"`
	Object string `json:"object"`
}

// HTTP formats the OSS-triple into a single http-URL,
// without authorization (use oss.Bucket.SignURL for that)
// and escape object when put to path w.r.t.
// https://datatracker.ietf.org/doc/html/rfc3986#section-2.2.
func (o OSSTriple) HTTP() string {
	return fmt.Sprintf("http://%s.%s/%s", o.Bucket, o.Host, url.PathEscape(o.Object))
}

// OSS formats the OSS-triple into an oss scheme URL.
func (o OSSTriple) OSS() string {
	return fmt.Sprintf("oss://%s/%s", o.Bucket, o.Object)
}

// ParseOSSURL parses the url into an OSS-triple.
// It accepts both http:// or oss:// schemes url.
// The second argument is retained for compatibility with existing callers.
func ParseOSSURL(u string, _ string) (o OSSTriple, err error) {
	parsed, err := url.Parse(u)
	if err != nil {
		return
	}
	switch parsed.Scheme {
	case "http", "https":
		s := strings.Split(parsed.Hostname(), ".")
		if len(s) < 3 || len(parsed.Path) < 2 {
			break
		}
		return OSSTriple{
			Host:   strings.Join(s[1:], "."),
			Bucket: s[0],
			Object: parsed.Path[1:],
		}, nil
	case "oss":
		if parsed.Host == "" || len(parsed.Path) < 2 {
			break
		}
		o.Bucket = parsed.Host
		o.Object = parsed.Path[1:]
		return
	default:
		// invalid
	}
	return o, fmt.Errorf("invalid url: %s", u)
}

// OSSPair contains a pair of object and local abs filepath.
type OSSPair struct {
	Bucket string `json:"bucket"`
	Obj    string `json:"obj"`
	Local  string `json:"local"`

	// optional, for COPY only
	SrcBucket string `json:"src_bucket,omitempty"`
}

// PutObjectFromFileAtBucket creates a new object from the local file,
// and returns the http response.
// It is copied from oss.Bucket.PutObjectFromFile to export Response.
func PutObjectFromFileAtBucket(b *oss.Bucket, objectKey, filePath string,
	options ...oss.Option) (resp *oss.Response, err error) {
	fd, err := os.Open(filePath)
	if err != nil {
		return
	}
	defer fd.Close()

	opts := oss.AddContentType(options, filePath, objectKey)

	request := &oss.PutObjectRequest{
		ObjectKey: objectKey,
		Reader:    fd,
	}
	resp, err = b.DoPutObject(request, opts)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	return
}
