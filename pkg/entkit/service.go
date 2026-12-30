package entkit

// ProjectResult 仅将成功的业务结果投影为 RPC 响应，失败时不读取可能伴随错误返回的部分数据。
func ProjectResult[T, Response any](value T, err error, project func(T) *Response) (*Response, error) {
	if err != nil {
		return nil, err
	}
	return project(value), nil
}
