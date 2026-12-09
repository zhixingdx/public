package resourcemetadata

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	apicommon "github.com/zhixingdx/public/api/apicommon/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const resourceMetadataValueMaxLength = 255

// SpaceLimits 限制一次实体元数据状态中的 space 和条目数量。
// 零值表示对应维度不额外设限，实体生成代码可按自身在线预算收紧。
type SpaceLimits struct {
	MaxSpaces          int
	MaxEntriesPerSpace int
	MaxEntries         int
}

// ValidateSpaces 校验公共 PB 的 oneof、命名、重复、模式一致性和可选实体预算。
func ValidateSpaces(spaces []*apicommon.ResourceMetadataSpace, limits SpaceLimits) error {
	limitValues := []struct {
		name  string
		value int
	}{
		{name: "MaxSpaces", value: limits.MaxSpaces},
		{name: "MaxEntriesPerSpace", value: limits.MaxEntriesPerSpace},
		{name: "MaxEntries", value: limits.MaxEntries},
	}
	for _, limit := range limitValues {
		if limit.value < 0 {
			return fmt.Errorf("%w: %s 不能小于 0", ErrInvalidLimits, limit.name)
		}
	}
	if limits.MaxSpaces > 0 && len(spaces) > limits.MaxSpaces {
		return fmt.Errorf("%w: space 数量超过 %d", ErrLimitExceeded, limits.MaxSpaces)
	}
	seenSpaces := make(map[string]struct{}, len(spaces))
	totalEntries := 0
	for _, space := range spaces {
		if space == nil {
			return fmt.Errorf("%w: space 不能为空", ErrInvalidEntry)
		}
		if err := validateSpace(space.Space); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidEntry, err)
		}
		if _, exists := seenSpaces[space.Space]; exists {
			return fmt.Errorf("%w: space %q 重复", ErrInvalidEntry, space.Space)
		}
		seenSpaces[space.Space] = struct{}{}
		if limits.MaxEntriesPerSpace > 0 && len(space.Entries) > limits.MaxEntriesPerSpace {
			return fmt.Errorf("%w: space %q 条目超过 %d", ErrLimitExceeded, space.Space, limits.MaxEntriesPerSpace)
		}
		totalEntries += len(space.Entries)
		if limits.MaxEntries > 0 && totalEntries > limits.MaxEntries {
			return fmt.Errorf("%w: owner 条目超过 %d", ErrLimitExceeded, limits.MaxEntries)
		}
		modes := make(map[string]bool, len(space.Entries))
		seenEntries := make(map[string]struct{}, len(space.Entries))
		for _, entry := range space.Entries {
			if err := validateEntry(entry); err != nil {
				return fmt.Errorf("%w: %v", ErrInvalidEntry, err)
			}
			_, isDocument := rawEntryDocument(entry)
			if previousDocument, exists := modes[entry.Name]; exists && previousDocument != isDocument {
				return fmt.Errorf("%w: name %q 不能混合 value/document", ErrInvalidEntry, entry.Name)
			}
			modes[entry.Name] = isDocument
			key := entry.Name + "\x00"
			if value, ok := rawEntryValue(entry); ok {
				key += value
			}
			if _, exists := seenEntries[key]; exists {
				return fmt.Errorf("%w: name %q 的 payload 重复", ErrInvalidEntry, entry.Name)
			}
			seenEntries[key] = struct{}{}
		}
	}
	return nil
}

// ValidateNames 校验批量 name 命令的非空、数量、格式和唯一性。
func ValidateNames(names []string, maxNames int) error {
	if maxNames < 0 {
		return fmt.Errorf("%w: MaxNames 不能小于 0", ErrInvalidLimits)
	}
	if len(names) == 0 {
		return fmt.Errorf("%w: names 不能为空", ErrInvalidEntry)
	}
	if maxNames > 0 && len(names) > maxNames {
		return fmt.Errorf("%w: names 数量超过 %d", ErrLimitExceeded, maxNames)
	}
	seen := make(map[string]struct{}, len(names))
	for _, name := range names {
		if err := validateName(name); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidEntry, err)
		}
		if _, exists := seen[name]; exists {
			return fmt.Errorf("%w: name %q 重复", ErrInvalidEntry, name)
		}
		seen[name] = struct{}{}
	}
	return nil
}

// NormalizeSpace 校验并返回按 name、payload 稳定排序的深拷贝。
func NormalizeSpace(space *apicommon.ResourceMetadataSpace) (*apicommon.ResourceMetadataSpace, error) {
	if err := ValidateSpaces([]*apicommon.ResourceMetadataSpace{space}, SpaceLimits{MaxSpaces: 1}); err != nil {
		return nil, err
	}
	result := CloneSpace(space)
	sortEntries(result.Entries)
	return result, nil
}

// NewValueEntry 构造并校验一条可检索字符串元数据。
func NewValueEntry(name, value string) (*apicommon.ResourceMetadataEntry, error) {
	entry := &apicommon.ResourceMetadataEntry{
		Name:    name,
		Payload: &apicommon.ResourceMetadataEntry_Value{Value: value},
	}
	if err := validateEntry(entry); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidEntry, err)
	}
	return entry, nil
}

// NewDocumentEntry 构造并校验一条不可检索文档元数据，并深拷贝输入 Struct。
func NewDocumentEntry(name string, document *structpb.Struct) (*apicommon.ResourceMetadataEntry, error) {
	entry := &apicommon.ResourceMetadataEntry{
		Name:    name,
		Payload: &apicommon.ResourceMetadataEntry_Document{Document: cloneDocument(document)},
	}
	if err := validateEntry(entry); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidEntry, err)
	}
	return entry, nil
}

// EntryValue 读取公共 oneof 的 value 分支。
func EntryValue(entry *apicommon.ResourceMetadataEntry) (string, bool) {
	return rawEntryValue(entry)
}

// EntryDocument 读取公共 oneof 的 document 分支并返回深拷贝。
func EntryDocument(entry *apicommon.ResourceMetadataEntry) (*structpb.Struct, bool) {
	document, ok := rawEntryDocument(entry)
	if !ok {
		return nil, false
	}
	return cloneDocument(document), true
}

// SelectSpace 从多个业务空间中提取唯一目标 space，并返回不共享可变 PB 状态的副本。
func SelectSpace(spaces []*apicommon.ResourceMetadataSpace, name string) (*apicommon.ResourceMetadataSpace, bool, error) {
	if err := validateSpace(name); err != nil {
		return nil, false, fmt.Errorf("%w: %v", ErrInvalidEntry, err)
	}
	var selected *apicommon.ResourceMetadataSpace
	for _, space := range spaces {
		if space == nil || space.Space != name {
			continue
		}
		if selected != nil {
			return nil, false, fmt.Errorf("%w: space %q 重复", ErrInvalidEntry, name)
		}
		selected = CloneSpace(space)
	}
	return selected, selected != nil, nil
}

// ReplaceSpace 只替换目标 space，保留其他空间并按 space 返回稳定排序的深拷贝。
func ReplaceSpace(existing []*apicommon.ResourceMetadataSpace, replacement *apicommon.ResourceMetadataSpace) []*apicommon.ResourceMetadataSpace {
	if replacement == nil {
		return CloneSpaces(existing)
	}
	result := make([]*apicommon.ResourceMetadataSpace, 0, len(existing)+1)
	for _, space := range existing {
		if space == nil || space.Space == replacement.Space {
			continue
		}
		result = append(result, CloneSpace(space))
	}
	result = append(result, CloneSpace(replacement))
	slices.SortFunc(result, func(left, right *apicommon.ResourceMetadataSpace) int {
		return strings.Compare(left.Space, right.Space)
	})
	return result
}

// CloneSpace 深拷贝单个公共 metadata space；nil 输入保持 nil。
func CloneSpace(space *apicommon.ResourceMetadataSpace) *apicommon.ResourceMetadataSpace {
	if space == nil {
		return nil
	}
	return proto.Clone(space).(*apicommon.ResourceMetadataSpace)
}

// CloneSpaces 深拷贝公共 metadata space 列表，避免跨层共享可变 PB。
func CloneSpaces(spaces []*apicommon.ResourceMetadataSpace) []*apicommon.ResourceMetadataSpace {
	result := make([]*apicommon.ResourceMetadataSpace, len(spaces))
	for index, space := range spaces {
		result[index] = CloneSpace(space)
	}
	return result
}

// CloneEntries 深拷贝公共 metadata entry 列表，供 space 级命令组装请求状态。
func CloneEntries(entries []*apicommon.ResourceMetadataEntry) []*apicommon.ResourceMetadataEntry {
	result := make([]*apicommon.ResourceMetadataEntry, len(entries))
	for index, entry := range entries {
		if entry != nil {
			result[index] = proto.Clone(entry).(*apicommon.ResourceMetadataEntry)
		}
	}
	return result
}

// validateEntry 校验公共条目的 oneof、字段名、value 和 document object 合同。
func validateEntry(entry *apicommon.ResourceMetadataEntry) error {
	if entry == nil {
		return fmt.Errorf("metadata entry 不能为空")
	}
	if err := validateName(entry.Name); err != nil {
		return err
	}
	switch payload := entry.Payload.(type) {
	case *apicommon.ResourceMetadataEntry_Value:
		if err := validateValue(payload.Value); err != nil {
			return fmt.Errorf("字段 %q: %w", entry.Name, err)
		}
		return nil
	case *apicommon.ResourceMetadataEntry_Document:
		if err := validateDocument(payload.Document); err != nil {
			return fmt.Errorf("字段 %q: %w", entry.Name, err)
		}
		return nil
	default:
		return fmt.Errorf("字段 %q 必须恰好设置 value 或 document", entry.Name)
	}
}

// validateSpace 只校验通用存储需要的非空 UTF-8 和长度边界。
func validateSpace(space string) error {
	if space == "" || !utf8.ValidString(space) || utf8.RuneCountInString(space) > 63 {
		return fmt.Errorf("space 必须是 1..63 个字符的有效 UTF-8")
	}
	return nil
}

// validateName 只校验通用存储需要的非空 UTF-8 和长度边界。
func validateName(name string) error {
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 63 {
		return fmt.Errorf("name 必须是 1..63 个字符的有效 UTF-8")
	}
	return nil
}

// validateValue 校验可检索值非空、无前后空白、UTF-8 有效且不超过存储长度。
func validateValue(value string) error {
	if value == "" {
		return fmt.Errorf("value 不能为空")
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("value 必须是有效 UTF-8")
	}
	if strings.TrimSpace(value) != value {
		return fmt.Errorf("value 不能包含前导或尾随空白")
	}
	if utf8.RuneCountInString(value) > resourceMetadataValueMaxLength {
		return fmt.Errorf("value 不能超过 %d 个字符", resourceMetadataValueMaxLength)
	}
	return nil
}

// validateDocument 校验 Struct 能稳定编码为 JSON object，不增加业务大小上限。
func validateDocument(document *structpb.Struct) error {
	if document == nil {
		return fmt.Errorf("document 不能为空")
	}
	if _, err := protojson.Marshal(document); err != nil {
		return fmt.Errorf("document 必须是有效 JSON object: %v", err)
	}
	return nil
}

// sortEntries 按 name、payload 类型和值提供确定性顺序。
func sortEntries(entries []*apicommon.ResourceMetadataEntry) {
	slices.SortFunc(entries, func(left, right *apicommon.ResourceMetadataEntry) int {
		if compared := strings.Compare(left.Name, right.Name); compared != 0 {
			return compared
		}
		leftValue, leftIsValue := rawEntryValue(left)
		rightValue, rightIsValue := rawEntryValue(right)
		if leftIsValue && rightIsValue {
			return strings.Compare(leftValue, rightValue)
		}
		if leftIsValue {
			return -1
		}
		if rightIsValue {
			return 1
		}
		leftDocument, _ := rawEntryDocument(left)
		rightDocument, _ := rawEntryDocument(right)
		leftBytes, _ := proto.MarshalOptions{Deterministic: true}.Marshal(leftDocument)
		rightBytes, _ := proto.MarshalOptions{Deterministic: true}.Marshal(rightDocument)
		return strings.Compare(string(leftBytes), string(rightBytes))
	})
}

// rawEntryValue 读取公共 oneof 的 value 分支且不复制数据。
func rawEntryValue(entry *apicommon.ResourceMetadataEntry) (string, bool) {
	if entry == nil {
		return "", false
	}
	payload, ok := entry.Payload.(*apicommon.ResourceMetadataEntry_Value)
	if !ok {
		return "", false
	}
	return payload.Value, true
}

// rawEntryDocument 读取公共 oneof 的 document 分支且不复制数据。
func rawEntryDocument(entry *apicommon.ResourceMetadataEntry) (*structpb.Struct, bool) {
	if entry == nil {
		return nil, false
	}
	payload, ok := entry.Payload.(*apicommon.ResourceMetadataEntry_Document)
	if !ok || payload.Document == nil {
		return nil, false
	}
	return payload.Document, true
}

// cloneDocument 深拷贝 Struct，防止行业 PB 与公共 PB 共享可变 map。
func cloneDocument(document *structpb.Struct) *structpb.Struct {
	if document == nil {
		return nil
	}
	return proto.Clone(document).(*structpb.Struct)
}
