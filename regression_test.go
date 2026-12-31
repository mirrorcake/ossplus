package ossplus

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
	"github.com/practigo/aliyun"
	"github.com/practigo/aliyun/sts"
)

func TestWorkerPool(t *testing.T) {
	cl, _ := oss.New("https://example.invalid", "test", "test")
	opt := ParallelOption{MaxParallel: 2, Routines: 16, Retries: 1}
	if err := ParallelLoadOSS(context.Background(), cl, nil, nil, opt); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	f := func(_ *oss.Bucket, _, _ string, n, _ int, _ string) error {
		called = true
		if n > 2 {
			t.Errorf("routines %d", n)
		}
		return nil
	}
	if err := ParallelLoadOSS(ctx, cl, []OSSPair{{Bucket: "example-bucket"}}, f, opt); !errors.Is(err, context.Canceled) || called {
		t.Fatal("cancelled job ran")
	}
	if err := ParallelLoadOSS(context.Background(), cl, []OSSPair{{Bucket: "AB"}}, f, opt); err == nil {
		t.Fatal("invalid bucket accepted")
	}
	var active atomic.Int32
	pairs := make([]OSSPair, 20)
	for i := range pairs {
		pairs[i].Bucket = "example-bucket"
	}
	err := ParallelLoadOSS(context.Background(), cl, pairs, func(_ *oss.Bucket, _, _ string, n, _ int, _ string) error {
		active.Add(1)
		defer active.Add(-1)
		time.Sleep(time.Millisecond)
		return errors.New("mock")
	}, opt)
	if err == nil || active.Load() != 0 {
		t.Fatal("workers not drained")
	}
	if err := ParallelLoadOSS(context.Background(), cl, pairs[:1], f, opt); err != nil {
		t.Fatal(err)
	}
}
func TestCacheIsolationAndPermissions(t *testing.T) {
	file := filepath.Join(t.TempDir(), "cache")
	cred := sts.Credentials{AccessKeyID: "dummy", Expiration: time.Now().Add(time.Hour)}
	var wg sync.WaitGroup
	for _, key := range []string{"roleA", "roleB"} {
		wg.Add(1)
		go func(k string) {
			defer wg.Done()
			if err := UpdateCredToCache(file, cred, k); err != nil {
				t.Error(err)
			}
		}(key)
	}
	wg.Wait()
	for _, key := range []string{"roleA", "roleB"} {
		if _, err := LoadCredFromCache(file, 2*time.Hour, key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := LoadCredFromCache(file, 2*time.Hour, "roleC"); err == nil {
		t.Fatal("cache identity ignored")
	}
	info, _ := os.Stat(file)
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	if err := os.WriteFile(file, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := UpdateCredToCache(file, cred, "key"); err != nil {
		t.Fatal(err)
	}
}
func TestHTTPSAndURLValidation(t *testing.T) {
	l, err := NewLoader("dummy", "dummy", "oss-cn-shanghai.aliyuncs.com")
	if err != nil {
		t.Fatal(err)
	}
	signed, err := l.Sign(context.Background(), "example-bucket", "a.ts", 60)
	if err != nil || signed[:8] != "https://" {
		t.Fatal("HTTPS default", err)
	}
	for _, uri := range []string{"http://example-bucket.oss-cn-shanghai.aliyuncs.com/a.ts", "https://example-bucket.oss-cn-shanghai.aliyuncs.com/a.ts", "oss://example-bucket/a.ts"} {
		p, err := ParseOSSURL(uri, "")
		if err != nil || p.Object != "a.ts" {
			t.Fatal(uri, err)
		}
	}
	if _, err := l.Sign(context.Background(), "AB", "x", 60); err == nil {
		t.Fatal("invalid bucket")
	}
	if _, err := NewLoader("dummy", "dummy", "example.invalid", SetMaxParallel(0)); err == nil {
		t.Fatal("invalid parallel options")
	}
}
func TestAssumeRole(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("Action") != "AssumeRole" || r.URL.Query().Get("AssumeRoleFor") != "" {
			t.Error("not standard AssumeRole")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte("{\"Credentials\":{\"AccessKeyId\":\"dummy\",\"AccessKeySecret\":\"dummy\",\"SecurityToken\":\"dummy\",\"Expiration\":\"2099-01-01T00:00:00Z\"}}"))
	}))
	defer srv.Close()
	_, err := GetServiceSTS(srv.Client(), aliyun.NewAccessKey("dummy", "dummy"), srv.URL, &sts.AssumeRoleParam{RoleArn: "acs:ram::123:role/example", RoleSessionName: "ossplus"}, 3600, 1)
	if err != nil {
		t.Fatal(err)
	}
}
func TestLoadCancellation(t *testing.T) {
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "HEAD" {
			w.Header().Set("Content-Length", "1")
			return
		}
		close(started)
		<-r.Context().Done()
	}))
	defer srv.Close()
	l, err := NewLoader("dummy", "dummy", srv.URL, SetMaxParallel(1))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- l.Load(ctx, Loads{Direction: Downloads, Data: []OSSPair{{Bucket: "example-bucket", Obj: "a.ts", Local: filepath.Join(t.TempDir(), "a")}}})
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("request not started")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancellation ignored")
	}
}

func TestResponseOrderAndRetry(t *testing.T) {
	cl, _ := oss.New("https://example.invalid", "dummy", "dummy")
	pairs := []OSSPair{{Bucket: "example-bucket", Obj: "first"}, {Bucket: "example-bucket", Obj: "second"}}
	data, err := ParallelLoadOSSWithData(context.Background(), cl, pairs, func(_ *oss.Bucket, obj, local string, n, tries int, extend string, rf ResponseFilter) (interface{}, error) {
		if obj == "first" {
			time.Sleep(5 * time.Millisecond)
		}
		return obj, nil
	}, nil, ParallelOption{MaxParallel: 2, Routines: 1, Retries: 1})
	if err != nil || len(data) != 2 || data[0] != "first" || data[1] != "second" {
		t.Fatal(data, err)
	}
	start := time.Now()
	if err := withRetries(func() error { return errors.New("dummy") }, 1, "test"); err == nil {
		t.Fatal("missing error")
	}
	if time.Since(start) > 500*time.Millisecond {
		t.Fatal("delay after final attempt")
	}
}
