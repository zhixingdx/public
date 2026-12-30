package objectstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/s3url"
)

// TemporaryUploadMarker 是受管临时对象独占的路径段，与可配置的清理根目录分离。
const TemporaryUploadMarker = "_upload"

// ConfirmedUploadID 以临时 UUID 为命名空间，用源版本生成固定长度 UUIDv8。
// 重复确认复用同一对象，重传不同版本不会覆盖已确认文件。此标识不参与授权。
func ConfirmedUploadID(temporaryID, etag, version string) string {
	if len(temporaryID) != 32 || strings.ToLower(temporaryID) != temporaryID || etag == "" {
		return ""
	}
	ns, err := uuid.Parse(temporaryID)
	if err != nil {
		return ""
	}
	id := uuid.NewHash(sha256.New(), ns, []byte(etag+"\x00"+version), 8)
	return hex.EncodeToString(id[:])
}

// IsTemporaryUploadURL 只用于识别须经确认的地址，存储服务另行核验桶、路径与业务范围。
func IsTemporaryUploadURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && strings.Contains(parsed.Path, "/"+TemporaryUploadMarker+"/")
}

// PrepareS3URLs 仅向 Static 提交临时对象。自有桶也必须确认，不能因不在平台域名配置中漏过。
func PrepareS3URLs(ctx context.Context, store ObjectStore, text string, prefixes []string) (string, error) {
	replacements := make(map[string]string)
	var urls []string
	for _, raw := range s3url.ExtractURLs(text) {
		clean := s3url.StripAuthParams(raw)
		if IsTemporaryUploadURL(clean) {
			// 富文本可能以 &amp; 编码预签参数。临时引用只使用 scheme、host 和 path。
			parsed, _ := url.Parse(raw)
			parsed.RawQuery = ""
			parsed.ForceQuery = false
			clean = parsed.String()
			if _, found := replacements[clean]; !found {
				urls = append(urls, clean)
				replacements[clean] = ""
			}
			if raw != clean {
				replacements[raw] = clean
			}
		} else if clean != raw && s3url.MatchPrefix(raw, prefixes) {
			replacements[raw] = clean
		}
	}
	if len(urls) > 0 {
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
		for _, src := range urls {
			dst := s3url.StripAuthParams(confirmed[src])
			if dst == "" || IsTemporaryUploadURL(dst) {
				return "", fault.ErrorForbidden("临时上传对象未确认")
			}
			replacements[src] = dst
		}
		for raw, clean := range replacements {
			if final, ok := confirmed[clean]; ok {
				replacements[raw] = s3url.StripAuthParams(final)
			}
		}
	}
	return s3url.ReplaceURLs(text, replacements), nil
}
