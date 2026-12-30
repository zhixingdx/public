package objectstore

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"

	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/auth"
	"github.com/zhixingdx/public/pkg/s3url"
)

// 同一服务能为多个业务字段签名。只有相同资源同一字段原有的私有对象可以保留，
// 外部链接、公开图片和刚签发的临时对象不在本次原值核验范围内。
type privateReference struct{ field, address string }

// privateReferences 从业务字段中收集受限文件引用。
func privateReferences(r UploadResource, row map[string]any) (map[privateReference]bool, error) {
	var refs map[privateReference]bool
	collect := func(field string) error {
		return visitUploadField(row, strings.Split(field, "."), func(_ map[string]any, _, raw string) error {
			for _, address := range s3url.ExtractURLs(raw) {
				u, err := url.Parse(address)
				if err != nil || !privateOwner(u.Path) || IsTemporaryUploadURL(address) {
					continue
				}
				// 地址的短效签名可能已过期或被编辑器转义。仍须精确匹配原始主机和对象路径。
				u.RawQuery, u.Fragment, u.ForceQuery = "", "", false
				if refs == nil {
					refs = make(map[privateReference]bool)
				}
				refs[privateReference{field, u.String()}] = true
			}
			return nil
		})
	}
	for field := range r.Fields {
		if err := collect(field); err != nil {
			return nil, err
		}
	}
	for _, field := range r.SignedFields {
		if err := collect(field); err != nil {
			return nil, err
		}
	}
	return refs, nil
}

// validatePrivateFields 联合核对私有对象的字段用途和业务来源。
func (rules UploadRules) validatePrivateFields(ctx context.Context, l *lang.CommonLang, r UploadResource, op, id string, row map[string]any) error {
	if rules.ReadSource == nil {
		return nil
	}
	requested, err := privateReferences(r, row)
	if err != nil {
		return err
	}
	if len(requested) == 0 {
		return nil
	}
	denied := func() error { return fault.ErrorForbidden("%s", l.GetNoPermissionMsg(ctx)) }
	if id == "" || r.Self && id != auth.StaffTenantID(ctx) || !r.Self && (op == r.Add || op == r.BatchAdd) {
		return denied()
	}
	kind := r.Kind
	if r.SourceKind != "" {
		kind = r.SourceKind
	}
	data, err := rules.ReadSource(ctx, kind, id, op == r.AddDraft)
	if err != nil {
		return err
	}
	var source map[string]any
	if len(data) == 0 || json.Unmarshal(data, &source) != nil {
		return denied()
	}
	if r.AddDraft != "" {
		source = map[string]any{"draft": source}
	}
	known, err := privateReferences(r, source)
	if err != nil {
		return err
	}
	for ref := range requested {
		if !known[ref] {
			return denied()
		}
	}
	return nil
}
