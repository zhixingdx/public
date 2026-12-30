// Package mixin 实现 Ent Schema 共用的 13 位严格字典序单调 Sonyflake 主键生成器。
package mixin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math"
	"net"
	"os"
	"sync"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"entgo.io/ent/schema/mixin"
	"github.com/sony/sonyflake"
	"github.com/zhixingdx/public/ent/ann"
)

const (
	// IDLength 是全局单调主键编码后的固定字节长度（13 位小写 Crockford Base32）。
	IDLength = 13
	// crockfordAlphabet 为严格按 ASCII 码值递增排列的 32 字符小写 Crockford Base32 字母表（排除 i、l、o、u）。
	crockfordAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	invalidBase32Byte = 0xff
)

var (
	// defaultStartTime 是 Sonyflake 的起始时间：2023-01-01 00:00:00 UTC。
	defaultStartTime = time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)

	globalSonyflake *sonyflake.Sonyflake
	globalMachineID uint16
	once            sync.Once

	processSeedOnce sync.Once
	processSeed16   uint16

	fallbackMu     sync.Mutex
	fallbackLastID uint64

	crockfordDecodeTable = func() [256]byte {
		var table [256]byte
		for i := range table {
			table[i] = invalidBase32Byte
		}
		for idx := 0; idx < len(crockfordAlphabet); idx++ {
			table[crockfordAlphabet[idx]] = byte(idx)
		}
		return table
	}()

	errInvalidID = errors.New("invalid 13-char crockford base32 sonyflake id")
)

func initProcessSeed() {
	processSeedOnce.Do(func() {
		host, _ := os.Hostname()
		var randomBytes [16]byte
		_, _ = rand.Read(randomBytes[:])
		h := sha256.New()
		_, _ = h.Write([]byte(host))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write(randomBytes[:])
		sum := h.Sum(nil)
		processSeed16 = binary.BigEndian.Uint16(sum[:2])
	})
}

func isPrivateOrCGNATIPv4(ip4 net.IP) bool {
	if ip4 == nil || ip4.IsLoopback() {
		return false
	}
	if ip4.IsPrivate() {
		return true
	}
	// 兼容云原生容器网络常用的 RFC 6598 CGNAT 网段（100.64.0.0/10，如阿里云 Terway / EKS）。
	return ip4[0] == 100 && (ip4[1]&0xc0) == 64
}

// ResolveMachineID 优先提取本机私有或 CGNAT IPv4 的低 16 位；无可用 IPv4 时回退到主机名与进程随机种子的稳定 16 位标识。
func ResolveMachineID(addrs []net.Addr) uint16 {
	for _, addr := range addrs {
		ipNet, ok := addr.(*net.IPNet)
		if !ok || ipNet.IP == nil {
			continue
		}
		ip4 := ipNet.IP.To4()
		if isPrivateOrCGNATIPv4(ip4) {
			return uint16(ip4[2])<<8 | uint16(ip4[3])
		}
	}
	initProcessSeed()
	return processSeed16
}

// NewSonyflake 使用给定的网卡地址枚举函数构造永不因缺少 RFC1918 私有 IPv4 而返回 nil 的 Sonyflake 实例。
func NewSonyflake(listAddrs func() ([]net.Addr, error)) *sonyflake.Sonyflake {
	return sonyflake.NewSonyflake(sonyflake.Settings{
		StartTime: defaultStartTime,
		MachineID: func() (uint16, error) {
			var addrs []net.Addr
			if listAddrs != nil {
				addrs, _ = listAddrs()
			}
			return ResolveMachineID(addrs), nil
		},
	})
}

// getSonyflake 返回全局单例 Sonyflake 实例及当前进程解析的 16 位机器标识。
func getSonyflake() (*sonyflake.Sonyflake, uint16) {
	once.Do(func() {
		addrs, _ := net.InterfaceAddrs()
		globalMachineID = ResolveMachineID(addrs)
		globalSonyflake = sonyflake.NewSonyflake(sonyflake.Settings{
			StartTime: defaultStartTime,
			MachineID: func() (uint16, error) {
				return globalMachineID, nil
			},
		})
	})
	return globalSonyflake, globalMachineID
}

// EncodeID 将 63 位非负 Sonyflake 整数编码为 13 位严格按 ASCII 字典序递增的小写 Crockford Base32 字符串。
func EncodeID(id uint64) string {
	id &= math.MaxInt64
	var buf [IDLength]byte
	buf[0] = crockfordAlphabet[(id>>60)&0x07]
	buf[1] = crockfordAlphabet[(id>>55)&0x1f]
	buf[2] = crockfordAlphabet[(id>>50)&0x1f]
	buf[3] = crockfordAlphabet[(id>>45)&0x1f]
	buf[4] = crockfordAlphabet[(id>>40)&0x1f]
	buf[5] = crockfordAlphabet[(id>>35)&0x1f]
	buf[6] = crockfordAlphabet[(id>>30)&0x1f]
	buf[7] = crockfordAlphabet[(id>>25)&0x1f]
	buf[8] = crockfordAlphabet[(id>>20)&0x1f]
	buf[9] = crockfordAlphabet[(id>>15)&0x1f]
	buf[10] = crockfordAlphabet[(id>>10)&0x1f]
	buf[11] = crockfordAlphabet[(id>>5)&0x1f]
	buf[12] = crockfordAlphabet[id&0x1f]
	return string(buf[:])
}

// DecodeID 将 13 位规范小写 Crockford Base32 主键还原为 63 位无符号整数，拒绝长度不符、非规范字符或最高保留位溢出的输入。
func DecodeID(id string) (uint64, error) {
	if len(id) != IDLength {
		return 0, errInvalidID
	}
	first := crockfordDecodeTable[id[0]]
	// Sonyflake 最高位（bit 63）固定为 0，首字符仅允许 '0'..'7'（0..7）。
	if first > 7 {
		return 0, errInvalidID
	}
	val := uint64(first)
	for i := 1; i < IDLength; i++ {
		d := crockfordDecodeTable[id[i]]
		if d == invalidBase32Byte {
			return 0, errInvalidID
		}
		val = (val << 5) | uint64(d)
	}
	return val, nil
}

func generateFallbackID(machineID uint16) string {
	fallbackMu.Lock()
	defer fallbackMu.Unlock()

	units10ms := time.Now().UTC().Sub(defaultStartTime).Milliseconds() / 10
	if units10ms < 1 {
		units10ms = 1
	}
	candidate := (uint64(units10ms&((1<<39)-1)) << 24) | (uint64(machineID) << 8)
	if candidate <= fallbackLastID {
		candidate = fallbackLastID + 1
	}
	candidate &= math.MaxInt64
	if candidate == 0 {
		candidate = 1
	}
	fallbackLastID = candidate
	return EncodeID(candidate)
}

// GenerateIDWith 使用指定的 Sonyflake 实例生成 13 位严格字典序单调 ID；实例为空或时钟异常耗尽重试时自动切换至同格式单调降级序列。
func GenerateIDWith(sf *sonyflake.Sonyflake, machineID uint16) string {
	if sf != nil {
		for range 3 {
			if id, err := sf.NextID(); err == nil && id <= math.MaxInt64 {
				return EncodeID(id)
			}
		}
	}
	return generateFallbackID(machineID)
}

// SonyflakeID 实现了基于 Sonyflake 算法与 13 位小写 Crockford Base32 编码的全局单调主键 mixin。
type SonyflakeID struct {
	mixin.Schema
}

// GenerateID 生成一个新的 13 位严格字典序单调 ID。
func GenerateID() string {
	sf, machineID := getSonyflake()
	return GenerateIDWith(sf, machineID)
}

// Fields 返回 SonyflakeID mixin 的字段定义（物理列保持 VARCHAR(15) 以兼容存量外键与种子标识边界）。
func (SonyflakeID) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").
			Comment("ID").
			Immutable().
			Unique().
			MaxLen(15).
			DefaultFunc(GenerateID).
			Annotations(ann.Field{
				PbIndex:    1,
				AutoCreate: true,
				Query: ann.FieldQuery{
					NotEq: true,
					In:    true,
					NotIn: true,
				},
			}),
	}
}

// Indexes 返回 SonyflakeID mixin 的索引定义。
func (SonyflakeID) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("id").Unique(),
	}
}

// ParseID 解析 13 位 Crockford Base32 ID 字符串，返回生成时间、16 位机器 ID 和 8 位序列号。
func ParseID(id string) (time.Time, uint16, uint16, error) {
	sfID, err := DecodeID(id)
	if err != nil {
		return time.Time{}, 0, 0, err
	}

	// Sonyflake 位分配:
	// +-----------------------------------------------------------------------------+
	// | 1 Bit Unused | 39 Bit Timestamp | 16 Bit Machine ID | 8 Bit Sequence ID |
	// +-----------------------------------------------------------------------------+
	timeOffset := sfID >> 24
	timestamp := timeOffset & ((1 << 39) - 1)
	machineID := uint16((sfID >> 8) & 0xFFFF)
	sequence := uint16(sfID & 0xFF)

	actualTime := defaultStartTime.Add(time.Duration(timestamp) * 10 * time.Millisecond)
	return actualTime, machineID, sequence, nil
}
