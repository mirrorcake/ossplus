package ossplus

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
)

// Loader ...
type Loader interface {
	Load(ctx context.Context, v Loads) (err error)

	Sign(ctx context.Context, bucket, obj string, expire int64) (uri string, err error)

	LoadWithData(ctx context.Context, v Loads, f ResponseFilter) (data []interface{}, err error)
}

// LoaderOption ...
type LoaderOption func(*loader)

// exported
const (
	Uploads   = "up"
	Downloads = "down"
	Copy      = "copy"
)

// Loads ...
type Loads struct {
	Direction string    `json:"direction"`
	Data      []OSSPair `json:"data"`
}

// Loader ...
type loader struct {
	cl  *oss.Client
	opt ParallelOption
}

// WithToken ...
func WithToken(token string) LoaderOption {
	return func(l *loader) {
		l.cl.Config.SecurityToken = strings.TrimSpace(token)
	}
}

// SetParallel ...
func SetParallel(opt ParallelOption) LoaderOption {
	return func(l *loader) {
		l.opt = opt
	}
}

// SetMaxParallel ...
func SetMaxParallel(v int) LoaderOption {
	return func(l *loader) {
		l.opt.MaxParallel = v
	}
}

// Load ...
func retryContext(ctx context.Context, tries int, f func() error) error {
	var err error
	for i := 0; i < tries; i++ {
		if err = ctx.Err(); err != nil {
			return err
		}
		err = f()
		if err == nil || !doNotRetry4xx(err) {
			return err
		}
		if i+1 < tries {
			timer := time.NewTimer(time.Duration(i+1) * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return err
}

func (l *loader) Load(ctx context.Context, v Loads) error {
	if v.Direction != Uploads && v.Direction != Downloads && v.Direction != Copy {
		return fmt.Errorf("unsupported load direction %q", v.Direction)
	}
	_, err := runLoads(ctx, l.cl, v.Data, l.opt, func(ctx context.Context, b *oss.Bucket, p OSSPair, n int) (interface{}, error) {
		return nil, retryContext(ctx, l.opt.Retries, func() error {
			opts := []oss.Option{oss.WithContext(ctx), oss.Routines(n)}
			switch v.Direction {
			case Downloads:
				return b.DownloadFile(p.Obj, p.Local, OSSDefaultPartSize, opts...)
			case Uploads:
				st, err := os.Stat(p.Local)
				if err != nil {
					return err
				}
				if st.Size() >= OSSBigFileThresh {
					return b.UploadFile(p.Obj, p.Local, IdealPartSize(st.Size()), opts...)
				}
				return b.PutObjectFromFile(p.Obj, p.Local, opts...)
			default:
				src := p.SrcBucket
				if src == "" {
					src = p.Bucket
				}
				return b.CopyFile(src, p.Local, p.Obj, OSSDefaultPartSize, opts...)
			}
		})
	})
	return err
}

func (l *loader) Sign(ctx context.Context, bucket, obj string, expire int64) (uri string, err error) {
	if err = ctx.Err(); err != nil {
		return
	}
	bk, bErr := l.cl.Bucket(bucket)
	if bErr != nil {
		return "", bErr
	}
	return bk.SignURL(obj, http.MethodGet, expire)
}

func (l *loader) LoadWithData(ctx context.Context, v Loads, rf ResponseFilter) ([]interface{}, error) {
	if v.Direction != Uploads {
		return nil, errors.New("response data is supported for uploads only")
	}
	return runLoads(ctx, l.cl, v.Data, l.opt, func(ctx context.Context, b *oss.Bucket, p OSSPair, n int) (interface{}, error) {
		var data interface{}
		err := retryContext(ctx, l.opt.Retries, func() error {
			st, err := os.Stat(p.Local)
			if err != nil {
				return err
			}
			var resp *oss.Response
			if st.Size() >= OSSBigFileThresh {
				if err = b.UploadFile(p.Obj, p.Local, IdealPartSize(st.Size()), oss.WithContext(ctx), oss.Routines(n)); err != nil {
					return err
				}
				headers, e := b.GetObjectDetailedMeta(p.Obj, oss.WithContext(ctx))
				if e != nil {
					return e
				}
				resp = &oss.Response{Headers: headers}
			} else {
				resp, err = PutObjectFromFileAtBucket(b, p.Obj, p.Local, oss.WithContext(ctx))
			}
			if err != nil {
				return err
			}
			if rf != nil {
				data, err = rf(resp)
			}
			return err
		})
		return data, err
	})
}

// NewLoader ...
func NewLoader(id, secret, endpoint string, opt ...LoaderOption) (Loader, error) {
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	u, e := url.Parse(endpoint)
	if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("invalid OSS endpoint")
	}
	cl, err := oss.New(endpoint, id, secret)
	if err != nil {
		return nil, err
	}
	l := &loader{
		cl: cl,
		opt: ParallelOption{
			// defaults
			MaxParallel: DefaultMaxParallelism,
			Routines:    16,
			Retries:     2,
		},
	}
	for _, f := range opt {
		f(l)
	}
	if l.opt.MaxParallel < 1 || l.opt.Routines < 1 || l.opt.Retries < 1 {
		return nil, errors.New("parallel options must be positive")
	}
	return l, nil
}
