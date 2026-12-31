package ossplus

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
)

// OSS related constants
const (
	// big file
	// ref from API
	// OSSMaxIdealPartNum  = OSSMaxPartNum / 10
	// OSSMinIdealPartNum  = OSSMaxPartNum / 500
	// OSSMaxIdealPartSize = 524288000 // 500*1024*1024
	// OSSMinIdealPartSize = 1048576   // 1024*1024
	// ossLoadRoutines     = 8         // for upload file (multipart)
	OSSMaxPartNum      = 10000
	OSSDefaultPartSize = int64(100 * 1024 * 1024)
	OSSBigFileThresh   = 1024 * 1024 * 1024 // 1G works well so far
	// parallel
	DefaultMaxParallelism = 1000 // regards of OS threads limit
)

// IdealPartSize determines the part-size for multi-part loads.
// TODO: copy logic from ossutil https://github.com/aliyun/ossutil.
func IdealPartSize(fileSize int64) int64 {
	partNum := fileSize / OSSDefaultPartSize
	if partNum >= OSSMaxPartNum {
		return fileSize / (OSSMaxPartNum - 1)
	}
	return OSSDefaultPartSize
}

func withRetries(f func() error, tries int, msg string) (err error) {
	if tries < 1 {
		return errors.New("retries must be positive")
	}
	var i int
	for i = 0; i < tries; i++ {
		if err = f(); err == nil {
			return
		}
		// increasing delay
		// TODO: more advanced strategy
		if i+1 < tries {
			time.Sleep(time.Duration(i+1) * time.Second)
		}
	}
	return fmt.Errorf("%s failed after %d tries: %w", msg, i, err)
}

func withErrRetries(f func() error, shouldRetry func(error) bool, tries int, msg string) (err error) {
	if tries < 1 {
		return errors.New("retries must be positive")
	}
	var i int
	for i = 0; i < tries; i++ {
		if err = f(); err == nil {
			return
		}
		// err != nil
		if shouldRetry != nil && !shouldRetry(err) {
			return err
		}
		if i+1 < tries {
			time.Sleep(time.Duration(i+1) * time.Second)
		}
	}
	return fmt.Errorf("%s failed after %d tries: %w", msg, i, err)
}

func doNotRetry4xx(err error) bool {
	var sErr oss.ServiceError
	if errors.As(err, &sErr) {
		if sErr.StatusCode >= 400 && sErr.StatusCode < 500 {
			return false
		}
	}
	return true
}

type ossLoadFunc func(b *oss.Bucket, obj, local string, routines, tries int, extend string) error

// DownloadOSS downloads an object to a local file with retries.
func DownloadOSS(b *oss.Bucket, obj, local string, routines, tries int, extend string) (err error) {
	if routines <= 1 {
		return withErrRetries(func() error {
			return b.GetObjectToFile(obj, local)
		}, doNotRetry4xx, tries, "download oss")
	}
	// TODO: use meta to get object size?
	partSize := OSSDefaultPartSize
	// return withRetries(func() error {
	// 	return b.DownloadFile(obj, local, partSize, oss.Routines(routines))
	// }, tries, fmt.Sprintf("download big (%d x %d)", partSize, routines))
	return withErrRetries(func() error {
		return b.DownloadFile(obj, local, partSize, oss.Routines(routines))
	}, doNotRetry4xx, tries, fmt.Sprintf("download big (%d x %d)", partSize, routines))
}

// UploadOSS uploads a local file to OSS and using multipart upload if needed.
func UploadOSS(b *oss.Bucket, obj, local string, routines, tries int, extend string) (err error) {
	if routines > 1 {
		var f os.FileInfo
		f, err = os.Stat(local)
		if err != nil {
			return
		}
		s := f.Size()
		if s >= OSSBigFileThresh {
			partSize := IdealPartSize(s)
			// start tries
			return withRetries(func() error {
				return b.UploadFile(obj, local, partSize, oss.Routines(routines), oss.Checkpoint(true, ""))
			}, tries, fmt.Sprintf("upload big (%d x %d)", partSize, routines))
		}
	}

	return withRetries(func() error {
		return b.PutObjectFromFile(obj, local)
	}, tries, "upload oss")
}

// CopyOSS ...
func CopyOSS(b *oss.Bucket, obj, local string, routines, tries int, extend string) (err error) {
	src := local
	dst := obj
	srcBucket := extend
	// b is the dest bucket
	if srcBucket == "" {
		srcBucket = b.BucketName // same bucket copy
	}

	// do not use CopyObject anyway if not sure whether the object > 1G
	objectBelow1G := false
	if objectBelow1G {
		return withRetries(func() error {
			_, cErr := b.CopyObject(src, dst)
			return cErr
		}, tries, "copy object")
	}

	// regardless of routines
	partSize := OSSDefaultPartSize
	return withRetries(func() error {
		// copy file can handle file size > 1GB (using multi-part underneath)
		return b.CopyFile(srcBucket, src, dst, partSize, oss.Routines(routines))
	}, tries, fmt.Sprintf("copy big (%d x %d)", partSize, routines))
}

// ossUploadResult links an OSSPair with the error loading it.
type ossUploadResult struct {
	Pair OSSPair
	Err  error
}

// runLoads bounds workers, drains in-flight jobs and preserves result order.
func runLoads(ctx context.Context, cl *oss.Client, pairs []OSSPair, opt ParallelOption,
	f func(context.Context, *oss.Bucket, OSSPair, int) (interface{}, error)) ([]interface{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opt.MaxParallel < 1 || opt.Routines < 1 || opt.Retries < 1 {
		return nil, errors.New("parallel options must be positive")
	}
	if len(pairs) == 0 {
		return []interface{}{}, nil
	}
	buckets := make([]*oss.Bucket, len(pairs))
	for i, p := range pairs {
		b, err := cl.Bucket(p.Bucket)
		if err != nil {
			return nil, err
		}
		buckets[i] = b
	}
	routines, workers := IdealParallel(opt, len(pairs))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan int)
	data := make([]interface{}, len(pairs))
	var wg sync.WaitGroup
	var once sync.Once
	var first error
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					continue
				}
				v, err := f(ctx, buckets[i], pairs[i], routines)
				if err != nil {
					once.Do(func() { first = fmt.Errorf("load %s: %w", pairs[i].Obj, err); cancel() })
				} else {
					data[i] = v
				}
			}
		}()
	}
dispatch:
	for i := range pairs {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
	wg.Wait()
	if first != nil {
		return data, first
	}
	return data, ctx.Err()
}

// IdealParallel ...
func IdealParallel(opt ParallelOption, nJobs int) (routines, n int) {
	if nJobs < 1 || opt.MaxParallel < 1 || opt.Routines < 1 {
		return 0, 0
	}
	n = nJobs
	if n > opt.MaxParallel {
		n = opt.MaxParallel
	}
	routines = opt.MaxParallel / n
	if routines > opt.Routines {
		routines = opt.Routines
	}
	return routines, n
}

// ParallelOption ...
type ParallelOption struct {
	MaxParallel int
	Routines    int
	Retries     int
}

// ParallelLoadOSS downloads/uploads the files from/to OSS in parallel.
// The number of the goroutines dispatched will be less than maxParallel
// while each pair of pairs getting as much goroutines as desiredRoutines.
// This func will block until all the upload completed without error,
// or any one error happends, or the context cancelled.
func ParallelLoadOSS(ctx context.Context, cl *oss.Client, pairs []OSSPair, f ossLoadFunc, opt ParallelOption) error {
	_, err := runLoads(ctx, cl, pairs, opt, func(ctx context.Context, b *oss.Bucket, p OSSPair, n int) (interface{}, error) {
		return nil, f(b, p.Obj, p.Local, n, opt.Retries, p.SrcBucket)
	})
	return err
}
