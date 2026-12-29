package ann

// Upsert 为当前表的 Create 和 CreateBulk 生成 OnConflict 系列方法。
// 只在确需原子处理唯一键冲突时声明，不开放 RPC。禁止与 AppendOnly 共用。
type Upsert struct{}

func (Upsert) Name() string { return "Upsert" }
