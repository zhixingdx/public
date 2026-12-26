package aireminder

import (
	"context"
	"errors"

	iam "github.com/zhixingdx/public/api/base/iam/v1"
	"google.golang.org/protobuf/proto"
)

// ActiveOwner 只在调用者已恢复的可信租户与渠道内，按原员工 ID 取公开状态。
// IAM 错误或回包与请求不符均保留待核实状态，不能直接当作离职。
func ActiveOwner(ctx context.Context, directory iam.BaseIamPortalPlusClient, tenant, staff string) (bool, error) {
	if directory == nil || tenant == "" || staff == "" {
		return false, errors.New("无法核实负责人")
	}
	response, err := directory.QueryAccessibleStaffs(ctx, &iam.QueryStaffPortalCrossTenantRequest{
		TenantIDs: []string{tenant}, IdIn: []string{staff}, Switch: proto.Bool(true),
		EmployeeStatus: proto.String("active"), IsChangePassword: proto.Bool(false), Limit: proto.Int32(1),
	})
	if err != nil || response == nil {
		return false, errors.New("无法读取负责人在职状态")
	}
	if len(response.Data) == 0 {
		return false, nil
	}
	if len(response.Data) != 1 || response.Data[0].GetId() != staff {
		return false, errors.New("负责人核对不一致")
	}
	return true, nil
}
