package table

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// JSONIndex 来自表字段的数组元素宽度声明。
type JSONIndex struct {
	Column string
	Width  int
}

type indexReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}
type indexClient interface {
	indexReader
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// MySQLIndexNames 只读取当前库的索引名称，避免依赖 SHOW INDEX 的列布局。
// 读取完毕后关闭游标，允许在持锁的同一条连接上继续执行 DDL。
func MySQLIndexNames(ctx context.Context, db indexReader, name string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT DISTINCT index_name FROM information_schema.statistics WHERE table_schema=DATABASE() AND table_name=?", name)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 索引: %w", name, err)
	}
	exists := map[string]bool{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, errors.Join(fmt.Errorf("读取 %s 索引名: %w", name, err), rows.Close())
		}
		exists[key] = true
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return exists, nil
}

// EnsureJSONIndexes 在建表锁内复用当前连接，为 MySQL 数组列补齐多值索引。
func EnsureJSONIndexes(ctx context.Context, db indexClient, name string, indexes ...JSONIndex) error {
	if len(indexes) == 0 {
		return nil
	}
	exists, err := MySQLIndexNames(ctx, db, name)
	if err != nil {
		return err
	}
	quote := func(id string) string { return "`" + strings.ReplaceAll(id, "`", "``") + "`" }
	for _, index := range indexes {
		key := "json_arr_item_" + index.Column
		if exists[key] {
			continue
		}
		if name == "" || index.Column == "" || index.Width <= 0 {
			return fmt.Errorf("无效的数组索引 %s.%s", name, index.Column)
		}
		stmt := fmt.Sprintf("ALTER TABLE %s ADD INDEX %s ((CAST(%s AS CHAR(%d) ARRAY)))", quote(name), quote(key), quote(index.Column), index.Width)
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("创建 %s.%s: %w", name, key, err)
		}
		exists[key] = true
	}
	return nil
}
