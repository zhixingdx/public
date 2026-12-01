// Package dataset client
package dataset

import "github.com/zhixingdx/public/api/rpcclient"

// GetRPC 获取 RPC 客户端
func GetRPC(endpoint string) BaseDatasetManageClient {
	return NewBaseDatasetManageClient(rpcclient.Connect(endpoint))
}

// GetPlusRPC 获取 PlusRPC 客户端
func GetPlusRPC(endpoint string) BaseDatasetManagePlusClient {
	return NewBaseDatasetManagePlusClient(rpcclient.Connect(endpoint))
}

// GetPortalRPC 获取 PortalRPC 客户端
func GetPortalRPC(endpoint string) BaseDatasetPortalClient {
	return NewBaseDatasetPortalClient(rpcclient.Connect(endpoint))
}

// GetPortalPlusRPC 获取 PortalPlusRPC 客户端
func GetPortalPlusRPC(endpoint string) BaseDatasetPortalPlusClient {
	return NewBaseDatasetPortalPlusClient(rpcclient.Connect(endpoint))
}
