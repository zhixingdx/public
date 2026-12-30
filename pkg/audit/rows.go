package audit

import (
	"context"
	"fmt"

	"entgo.io/ent/dialect/sql"
)

// ReadRows 在调用方的事务中读取已选定的对象。表名、主键和列只来自生成的投影，
// 不从请求拼接 SQL。调用方在读取前按权限收窄 ID，并决定是否加锁。
func ReadRows[ID any](ctx context.Context, db RecoveryStore, table, idColumn string, fields []Field, ids []ID, lock bool) (map[string]Values, error) {
	result := make(map[string]Values)
	if len(ids) == 0 {
		return result, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	_, result, err := ReadSelection[ID](ctx, db, table, idColumn, fields, func(q *sql.Selector) { q.Where(sql.In(idColumn, args...)) }, lock)
	return result, err
}

// ReadSelection 用同一个 SQL 查询按完整谓词读取主键和投影。读取前后均保留 NULL 与 JSON null 的区别。
func ReadSelection[ID any](ctx context.Context, db RecoveryStore, table, idColumn string, fields []Field, scope func(*sql.Selector), lock bool) (keys []ID, valuesByID map[string]Values, resultErr error) {
	if scope == nil {
		return nil, nil, ErrProjection
	}
	var ids []ID
	result := map[string]Values{}
	// 主键始终位于第一列，仅在投影明确包含它时写入快照。
	columns := []string{idColumn}
	positions := make([]int, len(fields))
	for i, field := range fields {
		if field.Column != idColumn {
			positions[i] = len(columns)
			columns = append(columns, field.Column)
		}
	}

	query := sql.Dialect(db.AuditDialect()).Select(columns...).From(sql.Table(table))
	scope(query)
	query.OrderBy(idColumn)
	if lock {
		query.ForUpdate()
	}
	statement, params := query.Query()
	rows, err := db.QueryContext(ctx, statement, params...)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if err := rows.Close(); resultErr == nil {
			resultErr = err
		}
	}()

	raw, dest := make([]any, len(columns)), make([]any, len(columns))
	for i := range raw {
		dest[i] = &raw[i]
	}
	for rows.Next() {
		var key ID
		dest[0] = &key
		if err := rows.Scan(dest...); err != nil {
			return nil, nil, err
		}
		raw[0] = key
		id := fmt.Sprint(key)
		if _, exists := result[id]; exists {
			return nil, nil, ErrProjection
		}
		ids = append(ids, key)
		values := make(Values, len(fields))
		for i, field := range fields {
			v := raw[positions[i]]
			if v == nil {
				continue // SQL NULL 不占键，JSON null 仍按原始文本编码。
			}
			value, err := SQLValue(field.Kind, v)
			if err != nil {
				return nil, nil, err
			}
			values[field.Name] = value
		}
		result[id] = values
	}
	return ids, result, rows.Err()
}
