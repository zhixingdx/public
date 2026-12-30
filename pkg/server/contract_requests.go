package server

import (
	"errors"
	"io"
	stdhttp "net/http"
	"net/url"
	"strconv"

	"github.com/go-kratos/kratos/v3/encoding/form"
	kerrors "github.com/go-kratos/kratos/v3/errors"
	"github.com/go-kratos/kratos/v3/transport/http"
	"github.com/gorilla/mux"
	"github.com/zhixingdx/public/api/fault"
	"github.com/zhixingdx/public/pkg/lang"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// WithContractRequests 启用版本化 HTTP 契约的严格请求绑定，沿用服务配置的正文上限与错误翻译。
func WithContractRequests() HTTPOption {
	return func(o *httpBuildOptions) { o.contractRequests = true }
}

// 业务主键按声明位宽解析，路径、批量查询共用正整数规则，不经浮点数中转。
func integerID(kind protoreflect.Kind) bool {
	return kind == protoreflect.Int32Kind || kind == protoreflect.Int64Kind
}

func parseContractID(raw string, kind protoreflect.Kind) (protoreflect.Value, bool) {
	if raw == "" || raw[0] < '1' || raw[0] > '9' {
		return protoreflect.Value{}, false
	}
	if kind == protoreflect.Int32Kind {
		id, err := strconv.ParseInt(raw, 10, 32)
		return protoreflect.ValueOfInt32(int32(id)), err == nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	return protoreflect.ValueOfInt64(id), err == nil
}

// 路径绑定资源 ID，列表与写入参数由 JSON 正文提供。GET 仅接受对应请求声明的查询字段，
// 详情的 id 只能出现一次，批量查询的 ids 允许重复。
func contractDecoders(l *lang.CommonLang, reason string, metadata map[string]string, tooLargeMessage func(*stdhttp.Request) string) HTTPOption {
	invalid := func(r *stdhttp.Request) error {
		if l == nil {
			return fault.ErrorBadRequest("Invalid request")
		}
		return fault.ErrorBadRequest("%s", l.GetParameterErrorMsg(r.Context(), RequestLangs(r)...))
	}
	decode := func(r *stdhttp.Request, v any) error {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			var tooLarge *stdhttp.MaxBytesError
			if errors.As(err, &tooLarge) {
				// 与已知长度的 413 响应一致，保留调用方用于识别业务错误的元数据。
				ke := kerrors.New(stdhttp.StatusRequestEntityTooLarge, reason, tooLargeMessage(r))
				if len(metadata) > 0 {
					ke = ke.WithMetadata(metadata)
				}
				return ke
			}
			return invalid(r)
		}
		msg, ok := v.(proto.Message)
		if !ok || r.URL.RawQuery != "" || protojson.Unmarshal(raw, msg) != nil {
			return invalid(r)
		}
		return nil
	}
	query := func(r *stdhttp.Request, v any) error {
		if r.URL.RawQuery == "" {
			return nil
		}
		q, err := url.ParseQuery(r.URL.RawQuery)
		msg, ok := v.(proto.Message)
		if err != nil || !ok {
			return invalid(r)
		}
		m := msg.ProtoReflect()
		fields := m.Descriptor().Fields()
		for key, values := range q {
			field := fields.ByJSONName(key)
			if field == nil || mux.Vars(r)[string(field.Name())] != "" || !field.IsList() && len(values) != 1 {
				return invalid(r)
			}
			if field.Name() == "ids" && field.IsList() && integerID(field.Kind()) {
				// 保留顺序和重复项，批量条数由每个方法自己的 PB 约束校验。
				ids := m.Mutable(field).List()
				for _, raw := range values {
					id, ok := parseContractID(raw, field.Kind())
					if !ok {
						return invalid(r)
					}
					ids.Append(id)
				}
				delete(q, key)
			}
		}
		if err := form.DecodeValues(msg, q); err != nil {
			return invalid(r)
		}
		return nil
	}
	// Go 客户端发送完整消息，正文中已有的标识必须与路径一致。
	path := func(r *stdhttp.Request, v any) error {
		msg, ok := v.(proto.Message)
		if !ok {
			return invalid(r)
		}
		m := msg.ProtoReflect()
		for name, id := range mux.Vars(r) {
			field := m.Descriptor().Fields().ByName(protoreflect.Name(name))
			if field == nil || field.IsList() || id == "" {
				return invalid(r)
			}
			var value protoreflect.Value
			switch {
			case field.Kind() == protoreflect.StringKind:
				value = protoreflect.ValueOfString(id)
			case name == "id" && integerID(field.Kind()):
				parsed, ok := parseContractID(id, field.Kind())
				if !ok {
					return invalid(r)
				}
				value = parsed
			default:
				return invalid(r)
			}
			if m.Has(field) && !m.Get(field).Equal(value) {
				return invalid(r)
			}
			m.Set(field, value)
		}
		return nil
	}
	return WithHTTPServerOptions(http.RequestDecoder(decode), http.RequestQueryDecoder(query), http.RequestVarsDecoder(path))
}
