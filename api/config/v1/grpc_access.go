package config

import (
	"encoding/json"
	"errors"
	"fmt"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// MergeGRPCAccess 合并项目和监听器的入站策略。缺省继承，名单整体替换（含显式 []），
// overrides 逐方法替换。两者均未配置时保留 nil，让未接入的监听器沿用原来的准入逻辑。
func MergeGRPCAccess(project, local *GrpcAccess) *GrpcAccess {
	if local == nil {
		return proto.CloneOf(project)
	}
	out := proto.CloneOf(local)
	if project == nil {
		return out
	}
	if out.Enabled == nil && project.Enabled != nil {
		out.Enabled = proto.Bool(project.GetEnabled())
	}
	if out.Normal == nil {
		out.Normal = proto.CloneOf(project.Normal)
	}
	if out.Sensitive == nil {
		out.Sensitive = proto.CloneOf(project.Sensitive)
	}
	for name, list := range project.Overrides {
		if out.Overrides == nil {
			out.Overrides = make(map[string]*structpb.ListValue)
		}
		if _, exists := out.Overrides[name]; !exists {
			out.Overrides[name] = proto.CloneOf(list)
		}
	}
	return out
}

// ProtoJSON 将显式 null 当作未设置。只有完全省略对象才允许使用缺省策略。
func optionalObject[T any](raw json.RawMessage) (map[string]T, error) {
	if raw == nil {
		return nil, nil
	}
	var fields map[string]T
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, errors.New("须为对象")
	}
	return fields, nil
}

// ValidateGRPCListenerJSON 在 ProtoJSON 解码后补查监听器的身份和准入配置。
// 主监听器和 extra 中的专用监听器共用同一规则。
func ValidateGRPCListenerJSON(fields map[string]json.RawMessage) error {
	if err := validateWorkloadJSON(fields["mtls"]); err != nil {
		return fmt.Errorf("mtls: %w", err)
	}
	if err := ValidateGRPCAccessJSON(fields["access"]); err != nil {
		return fmt.Errorf("access: %w", err)
	}
	return nil
}

func validateWorkloadJSON(raw json.RawMessage) error {
	fields, err := optionalObject[any](raw)
	if err != nil {
		return err
	}
	for _, key := range []string{"workloadPrefix", "workload_prefix", "workloadIdentities", "workload_identities"} {
		if value, ok := fields[key]; ok && value == nil {
			return fmt.Errorf("%s 不能为 null", key)
		}
	}
	return nil
}

// ValidateGRPCAccessJSON 在 ProtoJSON 解码后补查开关和名单类型。省略字段才允许继承，
// 显式 null 不能按缺省处理，ListValue 也不能混入非字符串值。
func ValidateGRPCAccessJSON(raw json.RawMessage) error {
	fields, err := optionalObject[any](raw)
	if err != nil {
		return err
	}
	for name, value := range fields {
		switch name {
		case "enabled":
			if _, ok := value.(bool); !ok {
				return errors.New("enabled 须为布尔值")
			}
		case "normal", "sensitive":
			if err := validateCallerList(name, value); err != nil {
				return err
			}
		case "overrides":
			methods, ok := value.(map[string]any)
			if !ok {
				return errors.New("overrides 须为对象")
			}
			for method, list := range methods {
				if err := validateCallerList("overrides."+method, list); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateCallerList(name string, value any) error {
	list, ok := value.([]any)
	if !ok {
		return fmt.Errorf("%s 须为服务名数组", name)
	}
	for i, item := range list {
		if _, ok := item.(string); !ok {
			return fmt.Errorf("%s[%d] 须为字符串", name, i)
		}
	}
	return nil
}
