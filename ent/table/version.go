package table

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/dialect/sql/schema"
)

// Versions 计算 Ent 物理表与整个服务的结构版本。文件位置、注释、表和索引的声明顺序
// 不入版本。列顺序、索引列顺序和数据库类型覆盖会影响实际建表，必须保留。
func Versions(tables []*schema.Table) (string, map[string]string, error) {
	versions := make(map[string]string, len(tables))
	for _, t := range tables {
		if t == nil || t.Name == "" || versions[t.Name] != "" {
			return "", nil, fmt.Errorf("结构清单的表名缺失或重复")
		}
		type index struct {
			Unique  bool
			Columns []string
			Options any
		}
		layout := struct {
			Name, Schema string
			Options      entsql.Annotation
			Columns      []schema.Column
			PrimaryKey   []string
			Indexes      map[string]index
		}{Name: t.Name, Schema: t.Schema, Indexes: map[string]index{}}
		// 仅保留 migrate 模板实际输出的建表选项，忽略位置和注释开关。
		if a := t.Annotation; a != nil {
			layout.Options = entsql.Annotation{Charset: a.Charset, Collation: a.Collation, Options: a.Options, Check: a.Check, Checks: a.Checks, Incremental: a.Incremental, IncrementStart: a.IncrementStart}
		}
		for _, c := range t.Columns {
			if c == nil || c.Name == "" {
				return "", nil, fmt.Errorf("%s 存在未命名的列", t.Name)
			}
			col := *c
			col.Comment = ""
			col.Key = ""
			// 表图分配空枚举列表，migrate 省略空值，二者代表同一列。
			if len(col.Enums) == 0 {
				col.Enums = nil
			}
			if len(col.SchemaType) == 0 {
				col.SchemaType = nil
			}
			layout.Columns = append(layout.Columns, col)
		}
		for _, pk := range t.PrimaryKey {
			if pk == nil || pk.Name == "" {
				return "", nil, fmt.Errorf("%s 存在未命名的主键列", t.Name)
			}
			layout.PrimaryKey = append(layout.PrimaryKey, pk.Name)
		}
		for _, ix := range t.Indexes {
			if ix == nil || ix.Name == "" {
				return "", nil, fmt.Errorf("%s 存在未命名的索引", t.Name)
			}
			if _, ok := layout.Indexes[ix.Name]; ok {
				return "", nil, fmt.Errorf("%s 索引重名 %s", t.Name, ix.Name)
			}
			item := index{Unique: ix.Unique, Options: ix.Annotation}
			for _, column := range ix.Columns {
				if column == nil || column.Name == "" {
					return "", nil, fmt.Errorf("%s.%s 缺少索引列", t.Name, ix.Name)
				}
				item.Columns = append(item.Columns, column.Name)
			}
			layout.Indexes[ix.Name] = item
		}
		v, err := layoutVersion(layout)
		if err != nil {
			return "", nil, fmt.Errorf("生成 %s 结构版本: %w", t.Name, err)
		}
		versions[t.Name] = v
	}
	version, err := layoutVersion(versions)
	return version, versions, err
}

func layoutVersion(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}
