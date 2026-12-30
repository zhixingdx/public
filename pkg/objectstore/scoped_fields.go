package objectstore

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"path"
	"strings"

	"github.com/go-kratos/kratos/v3/middleware"
	"github.com/go-kratos/kratos/v3/transport"
	static "github.com/zhixingdx/public/api/base/static/v1"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"github.com/zhixingdx/public/pkg/middleware/auth"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"github.com/zhixingdx/public/pkg/s3url"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// ConfirmAvatar 在认证后核验本人的上传归属，不接收调用方指定的账号或其他用途。
func ConfirmAvatar(ctx context.Context, store ObjectStore, kind, id string, avatar *string, l *lang.CommonLang) error {
	if avatar == nil || !hasTemporary(*avatar) {
		return nil
	}
	if id == "" || !IsTemporaryUploadURL(*avatar) {
		return fault.ErrorForbidden("%s", l.GetNoPermissionMsg(ctx))
	}
	scope := &static.UploadScope{ActorType: kind, ActorId: id, Purpose: "AVATAR"}
	clean, err := PrepareS3URLs(WithUploadScope(ctx, scope), store, *avatar, nil)
	if err != nil {
		return err
	}
	if clean == "" || hasTemporary(clean) {
		return fault.ErrorForbidden("%s", l.GetNoPermissionMsg(ctx))
	}
	*avatar = clean
	return nil
}

// UploadField 描述正式对象的展示方式和媒体约束。默认私有图片，平台展示资源沿用公开策略。
type UploadField struct {
	Public bool
	Media  UploadMedia
	// StaffAvatar 只在员工代设头像时登记已转正的原值。
	StaffAvatar bool
}

type UploadMedia uint8

const (
	ImageOnly UploadMedia = iota
	VideoOnly
	ImageOrVideo
	Attachment
)

// UploadResource 将签发入口与当前服务允许的操作、字段和用途统一登记。
// AddDraft 的 id 指向资源，Edit 的 id 指向待改记录或草稿。批量操作按行独立确认。
type UploadResource struct {
	Kind                                     string
	Add, AddDraft, Edit, BatchAdd, BatchEdit string
	Fields                                   map[string]string
	Options                                  map[string]UploadField
	// SignedFields 是能读取签名、但不能独立申请新上传的字段，如目录简介。
	SignedFields []string
	// Self 表示不接受资源 ID 的签发入口只允许修改本人所属单位。
	Self bool
	// SourceKind 在签发不接受 kind 的服务内部区分多种资源。
	SourceKind string
}

// UploadRules 只用于受 IAM 保护的 HTTP 入口，用途对应已存在的业务写权限。
type UploadRules struct {
	Issue     string
	Platform  bool
	Resources []UploadResource
	// CheckTarget 按当前租户和草稿状态检查已有资源；新建记录只需原有创建权限。
	CheckTarget func(context.Context, string, string, bool) error
	// ReadSource 只在客户端提交受管私有地址时读取当前记录或当前发布版的原始字段。
	// 不使用已签名的展示投影，避免一次写入反过来触发存储签名。
	ReadSource func(ctx context.Context, kind, id string, addDraft bool) ([]byte, error)
}

type uploadTarget struct {
	operation, purpose, resourceID string
	options                        UploadField
}

// 各服务的签发请求独立生成，鉴权只依赖决定业务操作的四个字段。
// 其余字段和请求类型原样交给后续校验和签发逻辑。
type uploadScope interface {
	GetPurpose() string
	GetResourceId() string
	GetKind() string
	GetAction() string
}

// resolve 在已登记资源中解析操作对应的上传目标。
func (rules UploadRules) resolve(q uploadScope) (uploadTarget, bool) {
	if q == nil || q.GetPurpose() == "" || q.GetResourceId() != strings.TrimSpace(q.GetResourceId()) || len(q.GetResourceId()) > 191 {
		return uploadTarget{}, false
	}
	for _, r := range rules.Resources {
		if q.GetKind() != r.Kind {
			continue
		}
		for field, purpose := range r.Fields {
			name := purpose
			if r.Kind != "" {
				// 内容按类型与字段选择用途。其他入口直接接受登记过的用途代码。
				name = strings.TrimPrefix(field, "draft.")
			}
			if name != q.GetPurpose() {
				continue
			}
			t := uploadTarget{operation: r.Add, purpose: purpose, options: r.Options[field]}
			switch {
			case q.GetAction() == "addDraft" && q.GetResourceId() != "":
				t.operation, t.resourceID = r.AddDraft, "draft:"+q.GetResourceId()
			case q.GetAction() != "":
				return uploadTarget{}, false
			case q.GetResourceId() != "":
				t.operation, t.resourceID = r.Edit, "edit:"+q.GetResourceId()
			}
			return t, t.operation != ""
		}
	}
	return uploadTarget{}, false
}

// Permission 放在 IAM 前，仅替换签发入口的操作权限检查。无法匹配的目的仍会在签发时拒绝。
func (rules UploadRules) Permission(next middleware.Handler) middleware.Handler {
	return func(ctx context.Context, req any) (any, error) {
		if tr, ok := transport.FromServerContext(ctx); ok && tr.Operation() == rules.Issue {
			q, _ := req.(uploadScope)
			if target, ok := rules.resolve(q); ok {
				ctx = auth.WithPermissionAlias(ctx, rules.Issue, target.operation)
			}
		}
		return next(ctx, req)
	}
}

// ValidImageUpload 只接受文件名与图片类型匹配的普通位图。头像与平台图标不能承载可执行文档。
func ValidImageUpload(filename, contentType string, size int64) bool {
	if filename == "" || filename != strings.TrimSpace(filename) || strings.ContainsAny(filename, "/\\\r\n\x00") || size <= 0 {
		return false
	}
	switch strings.ToLower(path.Ext(filename)) {
	case ".jpg", ".jpeg":
		return contentType == "image/jpeg"
	case ".png", ".gif", ".webp", ".avif", ".bmp":
		return contentType == "image/"+strings.TrimPrefix(strings.ToLower(path.Ext(filename)), ".")
	case ".ico":
		return contentType == "image/x-icon" || contentType == "image/vnd.microsoft.icon"
	}
	return false
}

// 视频字段及富文本只接收编辑器允许的媒体，通用文件走独立的附件用途。
func validFieldFile(media UploadMedia, q *static.ScopedUploadCredentialRequest) bool {
	switch media {
	case Attachment:
		return true
	case ImageOrVideo:
		if ValidImageUpload(q.Filename, q.Type, q.SizeBytes) {
			return true
		}
		fallthrough
	case VideoOnly:
		return strings.HasPrefix(q.Type, "video/") && len(q.Type) > len("video/")
	case ImageOnly:
		return ValidImageUpload(q.Filename, q.Type, q.SizeBytes)
	}
	return false
}

// staff 按当前员工所属范围确定上传主体。
func (rules UploadRules) staff(ctx context.Context, l *lang.CommonLang) (context.Context, string, error) {
	id, err := auth.GetID(ctx, l)
	if err != nil {
		return ctx, "", err
	}
	if rules.Platform {
		if auth.RestrictedTenantID(ctx) == "" {
			return ctx, "", fault.ErrorForbidden("%s", l.GetNoPermissionMsg(ctx))
		}
		return WithManageTenant(ctx, "platform"), id, nil
	}
	tenant, err := meta.GetTenantID(ctx)
	if err != nil || tenant == "" || tenant != auth.StaffTenantID(ctx) {
		return ctx, "", fault.ErrorForbidden("%s", l.GetNoPermissionMsg(ctx))
	}
	return ctx, id, nil
}

// IssueForStaff 只从认证上下文构造员工身份。storage 的服务名、桶和目录不能由 HTTP 请求指定。
func (rules UploadRules) IssueForStaff(ctx context.Context, store ObjectStore, l *lang.CommonLang, q *static.ScopedUploadCredentialRequest) (*static.GetUploadCredentialResponse, error) {
	ctx, id, err := rules.staff(ctx, l)
	if err != nil {
		return nil, err
	}
	target, ok := rules.resolve(q)
	if !ok || q.SizeBytes <= 0 || q.Type == "" || q.Filename == "" || q.Filename != strings.TrimSpace(q.Filename) ||
		q.Filename == "." || q.Filename == ".." || strings.ContainsAny(q.Filename, "/\\\r\n\x00") {
		return nil, fault.ErrorBadRequest("%s", l.GetParameterErrorMsg(ctx))
	}
	if rules.CheckTarget != nil && q.ResourceId != "" {
		if err := rules.CheckTarget(ctx, q.Kind, q.ResourceId, q.Action == "addDraft"); err != nil {
			return nil, err
		}
	}
	if !validFieldFile(target.options.Media, q) {
		return nil, fault.ErrorBadRequest("%s", l.GetParameterErrorMsg(ctx))
	}
	// 平台展示资源和站点标识需要匿名访问；临时对象仍私有。
	private := target.options.StaffAvatar || !rules.Platform && !target.options.Public
	return IssueTemporaryUpload(ctx, store, &static.GetUploadCredentialRequest{
		Dir: strings.ToLower(target.purpose), Private: &private, Type: q.Type, Filename: q.Filename, SizeBytes: q.SizeBytes,
		Scope: &static.UploadScope{ActorType: "staff", ActorId: id, Purpose: target.purpose, ResourceId: target.resourceID},
	})
}

// forWrite 按写入方法查找关联资源声明。
func (rules UploadRules) forWrite(op string) (UploadResource, bool) {
	if op != "" {
		for _, r := range rules.Resources {
			if r.Add == op || r.AddDraft == op || r.Edit == op || r.BatchAdd == op || r.BatchEdit == op {
				return r, true
			}
		}
	}
	return UploadResource{}, false
}

// ConfirmFields 放在身份、权限及 PB 校验之后，进入业务事务之前，避免网络调用占用数据库锁。
// 对含临时对象的命令在副本上操作；未登记字段中的临时地址和未完整确认的结果不得进入业务层。
func (rules UploadRules) ConfirmFields(store ObjectStore, l *lang.CommonLang) middleware.Middleware {
	return func(next middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req any) (any, error) {
			tr, ok := transport.FromServerContext(ctx)
			if !ok {
				return next(ctx, req)
			}
			r, ok := rules.forWrite(tr.Operation())
			if !ok {
				return next(ctx, req)
			}
			msg, ok := req.(proto.Message)
			if !ok {
				return nil, fault.ErrorBadRequest("%s", l.GetParameterErrorMsg(ctx))
			}
			if !containsUpload(msg.ProtoReflect(), rules.ReadSource != nil) {
				return next(ctx, req)
			}
			raw, err := protojson.Marshal(msg)
			if err != nil {
				return nil, fault.ErrorBadRequest("%s", l.GetParameterErrorMsg(ctx))
			}
			scoped, id, err := rules.staff(ctx, l)
			if err != nil {
				return nil, err
			}
			var approved staffAvatars
			if r.Options["avatar"].StaffAvatar {
				approved = make(staffAvatars)
				scoped = context.WithValue(scoped, staffAvatarKey{}, approved)
				ctx = context.WithValue(ctx, staffAvatarKey{}, approved)
			}
			result, err := rules.prepare(scoped, store, l, r, tr.Operation(), id, msg, raw)
			if err != nil {
				return nil, err
			}
			return next(ctx, result)
		}
	}
}

// 不含受管引用的常规保存只检查已赋值的字符串，不序列化整份正文和附件。
func containsUpload(msg protoreflect.Message, private bool) bool {
	var found bool
	msg.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList():
			items := v.List()
			for i := 0; i < items.Len() && !found; i++ {
				found = valueHasUpload(fd.Kind(), items.Get(i), private)
			}
		case fd.IsMap():
			v.Map().Range(func(k protoreflect.MapKey, item protoreflect.Value) bool {
				found = (fd.MapKey().Kind() == protoreflect.StringKind && hasUpload(k.String(), private)) || valueHasUpload(fd.MapValue().Kind(), item, private)
				return !found
			})
		default:
			found = valueHasUpload(fd.Kind(), v, private)
		}
		return !found
	})
	return found
}

// valueHasUpload 依字段类型检查标量及嵌套消息中的文件引用。
func valueHasUpload(kind protoreflect.Kind, value protoreflect.Value, private bool) bool {
	switch kind {
	case protoreflect.StringKind:
		return hasUpload(value.String(), private)
	case protoreflect.MessageKind:
		return containsUpload(value.Message(), private)
	}
	return false
}

// hasUpload 区分要确认的临时地址与受限文件地址。
func hasUpload(text string, private bool) bool {
	if private {
		return HasRestrictedReference(text)
	}
	return hasTemporary(text)
}

// hasTemporary 检查文本中是否出现待确认的临时引用。
func hasTemporary(text string) bool {
	if strings.Contains(text, "/"+TemporaryUploadMarker+"/") {
		return true
	}
	if strings.Contains(text, "%") {
		value, err := url.PathUnescape(text)
		if err == nil {
			return strings.Contains(value, "/"+TemporaryUploadMarker+"/")
		}
		// 正文中可能含有百分比文本，单个地址仍须独立检查。
		for _, candidate := range s3url.ExtractURLs(text) {
			if IsTemporaryUploadURL(candidate) {
				return true
			}
		}
	}
	return false
}

// prepare 为本次业务写入准备并确认受支持的对象字段。
func (rules UploadRules) prepare(ctx context.Context, store ObjectStore, l *lang.CommonLang, r UploadResource, op, id string, msg proto.Message, raw []byte) (proto.Message, error) {
	invalid := func() error { return fault.ErrorBadRequest("%s", l.GetParameterErrorMsg(ctx)) }
	var body map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return nil, invalid()
	}
	rows := []any{body}
	if op == r.BatchAdd || op == r.BatchEdit {
		rows, _ = body["data"].([]any)
	}
	// 整批先验证来源与目标，再执行有存储副作用的转正。仅保留旧值时不重复查询目标。
	temporary := hasTemporary(string(raw))
	type pendingRow struct {
		row       map[string]any
		id, scope string
	}
	var pending []pendingRow
	for _, entry := range rows {
		row, ok := entry.(map[string]any)
		if !ok {
			return nil, invalid()
		}
		key := ""
		rid, _ := row["id"].(string)
		switch op {
		case r.Edit, r.BatchEdit:
			if rid == "" {
				return nil, invalid()
			}
			key = "edit:" + rid
		case r.AddDraft:
			if rid == "" {
				return nil, invalid()
			}
			key = "draft:" + rid
		}
		if temporary && key != "" && rules.CheckTarget != nil {
			if err := rules.CheckTarget(ctx, r.Kind, rid, op == r.AddDraft); err != nil {
				return nil, err
			}
		}
		// 在临时转正之前核验输入，避免把同一请求里混入的其他正式地址当成本次回执。
		if err := rules.validatePrivateFields(ctx, l, r, op, rid, row); err != nil {
			return nil, err
		}
		if temporary {
			pending = append(pending, pendingRow{row, rid, key})
		}
	}
	if !temporary {
		return msg, nil
	}
	for _, entry := range pending {
		row, rid, key := entry.row, entry.id, entry.scope
		for field, purpose := range r.Fields {
			before, _ := row[field].(string)
			scope := &static.UploadScope{ActorType: "staff", ActorId: id, Purpose: purpose, ResourceId: key}
			if err := prepareField(WithUploadScope(ctx, scope), store, row, strings.Split(field, ".")); err != nil {
				return nil, err
			}
			if field == "avatar" && r.Options[field].StaffAvatar && IsTemporaryUploadURL(before) {
				urls := s3url.ExtractURLs(before)
				after, _ := row[field].(string)
				approved, _ := ctx.Value(staffAvatarKey{}).(staffAvatars)
				if len(urls) != 1 || urls[0] != before || after == "" || approved == nil {
					return nil, invalid()
				}
				approved[staffAvatar{rid, after}] = true
			}
		}
	}
	clean, err := s3url.MarshalNoEscape(body)
	if err != nil || hasTemporary(string(clean)) {
		return nil, invalid()
	}
	out := msg.ProtoReflect().New().Interface()
	if err := protojson.Unmarshal(clean, out); err != nil {
		return nil, invalid()
	}
	return out, nil
}

// prepareField 沿已登记的字段路径确认临时引用。
func prepareField(ctx context.Context, store ObjectStore, value any, parts []string) error {
	return visitUploadField(value, parts, func(parent map[string]any, key, raw string) error {
		if !hasTemporary(raw) {
			return nil
		}
		clean, err := PrepareS3URLs(ctx, store, raw, nil)
		if err != nil {
			return err
		}
		var result any
		dec := json.NewDecoder(strings.NewReader(clean))
		dec.UseNumber()
		if err = dec.Decode(&result); err != nil {
			return err
		}
		parent[key] = result
		return nil
	})
}

// 上传确认与原值核验共用嵌套数组及多语言字段的遍历规则。
func visitUploadField(value any, parts []string, visit func(map[string]any, string, string) error) error {
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			if err := visitUploadField(item, parts, visit); err != nil {
				return err
			}
		}
	case map[string]any:
		part := parts[0]
		if len(parts) > 1 {
			if err := visitUploadField(v[part], parts[1:], visit); err != nil {
				return err
			}
			if translations, ok := v[part+"I18n"].(map[string]any); ok {
				for _, item := range translations {
					if err := visitUploadField(item, parts[1:], visit); err != nil {
						return err
					}
				}
			}
			return nil
		}
		for _, key := range []string{part, part + "I18n"} {
			data, ok := v[key]
			if !ok {
				continue
			}
			raw, err := s3url.MarshalNoEscape(data)
			if err != nil {
				return err
			}
			if err := visit(v, key, string(raw)); err != nil {
				return err
			}
		}
	}
	return nil
}
