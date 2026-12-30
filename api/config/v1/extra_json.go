package config

import (
	"encoding/json"

	"google.golang.org/protobuf/encoding/protojson"
)

// 服务的 extra 把这三种消息嵌入普通 Go 结构体。读写时沿用 ProtoJSON 的字段名和时长格式，
// 让 DecodeExtra 和 encoding/json 都能拒绝证书或监听器中的未知字段。
func (x *ClientTls) UnmarshalJSON(data []byte) error { return protojson.Unmarshal(data, x) }
func (x *ClientTls) MarshalJSON() ([]byte, error)    { return protojson.Marshal(x) }

func (x *MutualTls) UnmarshalJSON(data []byte) error {
	if err := protojson.Unmarshal(data, x); err != nil {
		return err
	}
	return validateWorkloadJSON(data)
}

func (x *MutualTls) MarshalJSON() ([]byte, error) { return protojson.Marshal(x) }

func (x *ServerItem) UnmarshalJSON(data []byte) error {
	if err := protojson.Unmarshal(data, x); err != nil {
		return err
	}
	fields, err := optionalObject[json.RawMessage](data)
	if err != nil {
		return err
	}
	return ValidateGRPCListenerJSON(fields)
}

func (x *ServerItem) MarshalJSON() ([]byte, error) { return protojson.Marshal(x) }
