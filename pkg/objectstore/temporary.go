package objectstore

import (
	"context"

	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/s3url"
)

// PrepareS3URLs 确认文本中的受管临时对象，并保存完成确认的地址和去签名后的普通地址。
func PrepareS3URLs(ctx context.Context, store ObjectStore, text string, prefixes []string) (string, error) {
	urls := s3url.CollectURLsForPresign(text, prefixes)
	if len(urls) == 0 {
		return text, nil
	}
	confirmer, supported := store.(interface {
		ConfirmTemporaryUploads(context.Context, []string) (map[string]string, error)
	})
	if !supported {
		return "", fault.ErrorServiceUnavailable("当前对象存储未配置临时上传确认")
	}
	confirmed, err := confirmer.ConfirmTemporaryUploads(ctx, urls)
	if err != nil {
		return "", err
	}
	if confirmed == nil {
		confirmed = make(map[string]string, len(urls))
	}
	for _, objectURL := range urls {
		if confirmed[objectURL] == "" {
			confirmed[objectURL] = objectURL
		}
	}
	return s3url.ReplaceURLs(text, confirmed), nil
}
