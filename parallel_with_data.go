package ossplus

import (
	"context"
	"fmt"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
)

type ResponseFilter func(r *oss.Response) (interface{}, error)

// getCRC returns the crc64 checksum from the response header.
func GetCRC(r *oss.Response) (interface{}, error) {
	if r == nil {
		return nil, fmt.Errorf("missing OSS response")
	}
	return r.Headers.Get(oss.HTTPHeaderOssCRC64), nil
}

type ossDataFunc func(b *oss.Bucket, obj, local string, routines, tries int, extend string,
	f ResponseFilter) (interface{}, error)

// UploadOSSWithCRC ...
func UploadOSSWithResponse(b *oss.Bucket, obj, local string, routines, tries int, extend string,
	f ResponseFilter) (ret interface{}, err error) {

	err = withRetries(func() error {
		resp, pErr := PutObjectFromFileAtBucket(b, obj, local)
		if pErr != nil {
			return pErr
		}
		var fErr error
		if f != nil {
			ret, fErr = f(resp)
			if fErr != nil {
				return fmt.Errorf("filter response error: %w", fErr)
			}
		}
		return nil
	}, tries, "upload oss with response")

	return
}

// ParallelLoadOSSWithData returns results in input order.
func ParallelLoadOSSWithData(ctx context.Context, cl *oss.Client, pairs []OSSPair,
	df ossDataFunc, rf ResponseFilter, opt ParallelOption) ([]interface{}, error) {
	return runLoads(ctx, cl, pairs, opt, func(ctx context.Context, b *oss.Bucket, p OSSPair, n int) (interface{}, error) {
		return df(b, p.Obj, p.Local, n, opt.Retries, p.SrcBucket, rf)
	})
}
