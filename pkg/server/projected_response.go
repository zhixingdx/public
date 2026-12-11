package server

import (
	"encoding/json"
	stdhttp "net/http"
	"slices"

	kratosjson "github.com/go-kratos/kratos/contrib/encoding/json/v3"
	kratosprotojson "github.com/go-kratos/kratos/v3/encoding/protojson"
	"github.com/go-kratos/kratos/v3/transport"
	"github.com/go-kratos/kratos/v3/transport/http"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// WithProjectedJSONResponses 让指定读取动作仅输出实际赋值的记录字段，同时保留列表分页元数据的默认值。
func WithProjectedJSONResponses(operations ...string) HTTPOption {
	return WithHTTPServerOptions(http.ResponseEncoder(func(w stdhttp.ResponseWriter, r *stdhttp.Request, v any) error {
		tr, ok := transport.FromServerContext(r.Context())
		msg, isProto := v.(proto.Message)
		if !ok || !isProto || !slices.Contains(operations, tr.Operation()) {
			return http.DefaultResponseEncoder(w, r, v)
		}

		codec, _ := http.CodecForRequest(r, "Accept")
		var opts protojson.MarshalOptions
		switch codec.Name() {
		case "json":
			opts = kratosjson.MarshalOptions
		case "protojson":
			opts = kratosprotojson.MarshalOptions
		default:
			return http.DefaultResponseEncoder(w, r, v)
		}

		body, err := projectedJSON(opts, msg)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/"+codec.Name())
		_, err = w.Write(body)
		return err
	}))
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
		case "data", "page", "pageSize", "count", "totalPages":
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
