// Package unitdirectory 维护按项目隔离、与消费者无关的单位和渠道公开状态。
// 发布者只持有本域签发密钥。读取者验证版本与时效后使用进程内的只读投影。
package unitdirectory

import (
	"errors"
	"regexp"
	"slices"

	"github.com/zhixingdx/public/pkg/middleware/meta"
)

const (
	MaxRealms = 10000
	MaxUnits  = 100000
)

var (
	validRealm = regexp.MustCompile("^[a-z][a-z0-9-]{1,30}$")
	errInvalid = errors.New("单位目录字段无效或超出容量")
)

// Unit 仅含单位的稳定标识、所属渠道、当前可用渠道及官方身份。
// 单位或渠道停用时 ActiveRealm 为空，停用不改变单位归属及官方身份。
type Unit struct {
	ID          string `json:"id"`
	Realm       string `json:"realm"`
	ActiveRealm string `json:"activeRealm,omitempty"`
	Official    bool   `json:"official,omitempty"`
}

// Snapshot 构建后不可变，允许多个读者共用。
type Snapshot struct {
	realms   map[string]struct{}
	units    map[string]Unit
	official []string
}

// NewSnapshot 将单位记录和启用渠道组装为查询快照。
func NewSnapshot(realms []string, units []Unit) (*Snapshot, error) {
	if len(units) > MaxUnits || len(realms) > MaxRealms {
		return nil, errInvalid
	}
	s := &Snapshot{realms: make(map[string]struct{}, len(realms)), units: make(map[string]Unit, len(units))}
	for _, name := range realms {
		if !validRealm.MatchString(name) || s.HasRealm(name) {
			return nil, errInvalid
		}
		s.realms[name] = struct{}{}
	}
	for _, u := range units {
		if _, ok := s.units[u.ID]; ok || !meta.ValidUnitID(u.ID) || !s.HasRealm(u.Realm) || (u.ActiveRealm != "" && u.ActiveRealm != u.Realm) {
			return nil, errInvalid
		}
		s.units[u.ID] = u
		if u.Official {
			s.official = append(s.official, u.ID)
		}
	}
	slices.Sort(s.official)
	return s, nil
}

// Unit 按单位标识查询快照中的归属与状态。
func (s *Snapshot) Unit(id string) (Unit, bool) { u, ok := s.units[id]; return u, ok }

// HasRealm 判断指定渠道是否属于已发布目录。
func (s *Snapshot) HasRealm(name string) bool { _, ok := s.realms[name]; return ok }

// OfficialIDs 提取当前快照中的官方单位标识集合。
func (s *Snapshot) OfficialIDs(scope []string) []string {
	if len(scope) == 0 {
		return slices.Clone(s.official)
	}
	var ids []string
	for _, id := range scope {
		if s.units[id].Official {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}
