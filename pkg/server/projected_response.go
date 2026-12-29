package server

import (
	"encoding/json"
	stdhttp "net/http"
	"slices"

	"github.com/go-kratos/kratos/v3/transport"
	"github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// WithProjectedJSONResponses 让指定读取动作仅输出实际赋值的记录字段，同时保留列表分页元数据的默认值。
func WithProjectedJSONResponses(operations ...string) HTTPOption {
	return func(o *httpBuildOptions) { o.projected = append(o.projected, operations...) }
}

// jsonResponse 对所有 PB 端点使用同一个 ProtoJSON 契约，独立消费者无需初始化进程级选项。
func jsonResponse(operations []string) http.EncodeResponseFunc {
	return func(w stdhttp.ResponseWriter, r *stdhttp.Request, v any) error {
		msg, ok := v.(proto.Message)
		if !ok {
			return http.DefaultResponseEncoder(w, r, v)
		}
		codec, _ := http.CodecForRequest(r, "Accept")
		if codec.Name() != "json" && codec.Name() != "protojson" {
			return http.DefaultResponseEncoder(w, r, v)
		}
		// 无 presence 的标量和集合始终输出，未设置的消息与 optional 字段保持省略。
		opts := protojson.MarshalOptions{EmitDefaultValues: true}
		tr, ok := transport.FromServerContext(r.Context())
		projected := ok && slices.Contains(operations, tr.Operation())
		var body []byte
		var err error
		if projected {
			body, err = projectedJSON(opts, msg)
		} else {
			body, err = opts.Marshal(msg)
		}
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/"+codec.Name())
		if r.Method == stdhttp.MethodHead {
			return nil
		}
		_, err = w.Write(body)
		return err
	}
}

func projectedJSON(opts protojson.MarshalOptions, msg proto.Message) ([]byte, error) {
	sparse := opts
	sparse.EmitUnpopulated, sparse.EmitDefaultValues = false, false
	body, err := sparse.Marshal(msg)
	m := msg.ProtoReflect()
	data := m.Descriptor().Fields().ByName("data")
	if err != nil || data == nil || !data.IsList() || data.Message() == nil {
		return body, err
	}

	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		switch fields.Get(i).Name() {
		case "data", "page", "page_size", "count", "total_pages", "total", "search_after", "next_cursor", "has_more":
		default:
			return body, nil
		}
	}
	// 标准集合消息只在 data 内携带记录。空集合与分页字段继续遵循当前 codec 的契约。
	defaults, err := opts.Marshal(m.New().Interface())
	if err != nil {
		return nil, err
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(defaults, &envelope); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	return json.Marshal(envelope)
}
