package audit

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	public "github.com/zhixingdx/public/api/base/audit/v1"
	iam "github.com/zhixingdx/public/api/base/iam/v1"
	"github.com/zhixingdx/public/api/config"
	"github.com/zhixingdx/public/pkg/middleware/auth"
	"github.com/zhixingdx/public/pkg/middleware/meta"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

type producerTestService struct {
	public.UnimplementedBaseAuditPortalPlusServer
	bindings      map[string]string
	mu            sync.Mutex
	appends       []string
	confirms      []string
	manageAppends []string
	manageConfirm []string
}

type producerTestManageService struct {
	public.UnimplementedBaseAuditManagePlusServer
	base *producerTestService
}

func (s *producerTestManageService) validateManageTenant(ctx context.Context, tenant string) error {
	md, _ := metadata.FromIncomingContext(ctx)
	if len(md.Get("x-md-global-tenantid")) != 0 || !meta.ValidTenantID(tenant) {
		return status.Error(codes.PermissionDenied, "unexpected portal tenant header on manage rpc")
	}
	if s.base.bindings == nil {
		return nil
	}
	p, ok := peer.FromContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "missing peer")
	}
	cert := p.AuthInfo.(credentials.TLSInfo).State.VerifiedChains[0][0]
	bound := s.base.bindings[cert.URIs[0].String()]
	if tenant != bound {
		return status.Error(codes.PermissionDenied, "tenant mismatch")
	}
	return nil
}

func (s *producerTestManageService) AppendRecords(ctx context.Context, req *public.ManageAppendRecordsRequest) (*public.AppendRecordsReply, error) {
	if err := s.validateManageTenant(ctx, req.GetTenantID()); err != nil {
		return nil, err
	}
	s.base.mu.Lock()
	defer s.base.mu.Unlock()
	tenant := req.GetTenantID()
	reply := new(public.AppendRecordsReply)
	for _, r := range req.Items {
		s.base.appends = append(s.base.appends, tenant+"/"+r.EventID)
		s.base.manageAppends = append(s.base.manageAppends, tenant+"/"+r.EventID)
		receipt := &public.RecordReceipt{SourceDeploymentID: r.SourceDeploymentID, EventID: r.EventID, Status: "accepted", StorageTarget: "cloud"}
		if r.DeleteMode == "soft" {
			receipt.Status, receipt.StorageTarget, receipt.RecordID = "stored", "database", tenant+"/"+r.EventID
		}
		reply.Data = append(reply.Data, receipt)
	}
	return reply, nil
}

func (s *producerTestManageService) ConfirmSoftDelete(ctx context.Context, req *public.ManageConfirmSoftDeleteRequest) (*public.AppendRecordsReply, error) {
	tenant := req.GetTenantID()
	if err := s.validateManageTenant(ctx, tenant); err != nil {
		return nil, err
	}
	s.base.mu.Lock()
	defer s.base.mu.Unlock()
	reply := new(public.AppendRecordsReply)
	for _, id := range req.RecordIDs {
		if !strings.HasPrefix(id, tenant+"/") {
			return nil, status.Error(codes.PermissionDenied, "record owner")
		}
		s.base.confirms = append(s.base.confirms, id)
		s.base.manageConfirm = append(s.base.manageConfirm, id)
		hash := sha256.Sum256([]byte(id))
		reply.Data = append(reply.Data, &public.RecordReceipt{SourceDeploymentID: req.SourceDeploymentID, EventID: fmt.Sprintf("soft-delete-confirm:%x", hash), RecordID: "confirm/" + id, Status: "stored", StorageTarget: "database"})
	}
	return reply, nil
}

func (s *producerTestManageService) ConfirmArchiveRestore(ctx context.Context, req *public.ManageConfirmArchiveRestoreRequest) (*public.AppendRecordsReply, error) {
	tenant := req.GetTenantID()
	if err := s.validateManageTenant(ctx, tenant); err != nil {
		return nil, err
	}
	s.base.mu.Lock()
	defer s.base.mu.Unlock()
	reply := new(public.AppendRecordsReply)
	for _, item := range req.Items {
		if !strings.HasPrefix(item.GetRecordID(), tenant+"/") {
			return nil, status.Error(codes.PermissionDenied, "record owner")
		}
		entry := "restore:" + item.GetRecordID() + "->" + item.GetRestoredBizID()
		s.base.confirms = append(s.base.confirms, entry)
		s.base.manageConfirm = append(s.base.manageConfirm, entry)
		hash := sha256.Sum256([]byte(item.GetRecordID()))
		reply.Data = append(reply.Data, &public.RecordReceipt{SourceDeploymentID: req.SourceDeploymentID, EventID: fmt.Sprintf("soft-delete-restore:%x", hash), RecordID: "restore/" + item.GetRecordID(), Status: "stored", StorageTarget: "database"})
	}
	return reply, nil
}

// producerTestTenant 从真实 TLS 握手取得绑定租户，并核验发送者期望的路由。
func (s *producerTestService) producerTestTenant(ctx context.Context) (string, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	routed := md.Get("x-md-global-tenantid")
	if len(routed) != 1 || !meta.ValidTenantID(routed[0]) || len(md.Get("x-oipivot-audit-tenant-bin")) != 0 || len(md.Get("x-oipivot-audit-expected-tenant-bin")) != 0 {
		return "", status.Error(codes.PermissionDenied, "invalid tenant metadata")
	}
	if s.bindings == nil {
		return routed[0], nil
	}
	p, ok := peer.FromContext(ctx)
	if !ok {
		return "", status.Error(codes.Unauthenticated, "missing peer")
	}
	cert := p.AuthInfo.(credentials.TLSInfo).State.VerifiedChains[0][0]
	tenant := s.bindings[cert.URIs[0].String()]
	if routed[0] != tenant {
		return "", status.Error(codes.PermissionDenied, "tenant mismatch")
	}
	return tenant, nil
}

// AppendRecords 在服务端将回执绑定到实际证书身份，两个租户可复用同一个事件号。
func (s *producerTestService) AppendRecords(ctx context.Context, req *public.AppendRecordsRequest) (*public.AppendRecordsReply, error) {
	tenant, err := s.producerTestTenant(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	reply := new(public.AppendRecordsReply)
	for _, r := range req.Items {
		s.appends = append(s.appends, tenant+"/"+r.EventID)
		receipt := &public.RecordReceipt{SourceDeploymentID: r.SourceDeploymentID, EventID: r.EventID, Status: "accepted", StorageTarget: "cloud"}
		if r.DeleteMode == "soft" {
			receipt.Status, receipt.StorageTarget, receipt.RecordID = "stored", "database", tenant+"/"+r.EventID
		}
		reply.Data = append(reply.Data, receipt)
	}
	return reply, nil
}

// ConfirmSoftDelete 拒绝证书范围之外的记录，返回协议要求的确定性确认标识。
func (s *producerTestService) ConfirmSoftDelete(ctx context.Context, req *public.ConfirmSoftDeleteRequest) (*public.AppendRecordsReply, error) {
	tenant, err := s.producerTestTenant(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	reply := new(public.AppendRecordsReply)
	for _, id := range req.RecordIDs {
		if !strings.HasPrefix(id, tenant+"/") {
			return nil, status.Error(codes.PermissionDenied, "record owner")
		}
		s.confirms = append(s.confirms, id)
		hash := sha256.Sum256([]byte(id))
		reply.Data = append(reply.Data, &public.RecordReceipt{SourceDeploymentID: req.SourceDeploymentID, EventID: fmt.Sprintf("soft-delete-confirm:%x", hash), RecordID: "confirm/" + id, Status: "stored", StorageTarget: "database"})
	}
	return reply, nil
}

func (s *producerTestService) ConfirmArchiveRestore(ctx context.Context, req *public.ConfirmArchiveRestoreRequest) (*public.AppendRecordsReply, error) {
	tenant, err := s.producerTestTenant(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	reply := new(public.AppendRecordsReply)
	for _, item := range req.Items {
		if !strings.HasPrefix(item.GetRecordID(), tenant+"/") {
			return nil, status.Error(codes.PermissionDenied, "record owner")
		}
		s.confirms = append(s.confirms, "restore:"+item.GetRecordID()+"->"+item.GetRestoredBizID())
		hash := sha256.Sum256([]byte(item.GetRecordID()))
		reply.Data = append(reply.Data, &public.RecordReceipt{SourceDeploymentID: req.SourceDeploymentID, EventID: fmt.Sprintf("soft-delete-restore:%x", hash), RecordID: "restore/" + item.GetRecordID(), Status: "stored", StorageTarget: "database"})
	}
	return reply, nil
}

type producerTestCA struct {
	dir  string
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// testCA 仅为本次测试生成 CA；客户端验证服务端，服务端验证每个租户的身份。
func testCA(t *testing.T) producerTestCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	now := time.Now()
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err = x509.ParseCertificate(der)
	require.NoError(t, err)
	ca := producerTestCA{dir: t.TempDir(), cert: cert, key: key}
	require.NoError(t, os.WriteFile(filepath.Join(ca.dir, "ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	return ca
}

// issue 为模拟的真实端点和租户分别签发叶证书。
func (ca producerTestCA) issue(t *testing.T, name string, serial int64, server bool) TenantCredential {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(serial), NotBefore: ca.cert.NotBefore, NotAfter: ca.cert.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature}
	if server {
		leaf.DNSNames = []string{name}
		leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	} else {
		uri, err := url.Parse("spiffe://project.example/producer/" + name)
		require.NoError(t, err)
		leaf.URIs = []*url.URL{uri}
		leaf.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca.cert, &key.PublicKey, ca.key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	paths := TenantCredential{CertFile: filepath.Join(ca.dir, name+".pem"), KeyFile: filepath.Join(ca.dir, name+".key")}
	require.NoError(t, os.WriteFile(paths.CertFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600))
	require.NoError(t, os.WriteFile(paths.KeyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600))
	return paths
}

// testProducerConfig 使用与生成的服务相同的配置路径。
func testProducerConfig(t *testing.T, endpoint string, settings ProducerConfig) *config.Config {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"auditProducer": settings})
	require.NoError(t, err)
	var extra structpb.Struct
	require.NoError(t, extra.UnmarshalJSON(raw))
	return &config.Config{Services: map[string]string{"base-audit": endpoint}, Server: &config.Server{Name: "one", Env: "test"}, Extra: &extra}
}

// TestProducerRoutesArchivesAndConfirmationsByCertificate 验证 TLS、租户路由及归档前置/提交后确认语义。
func TestProducerRoutesArchivesAndConfirmationsByCertificate(t *testing.T) {
	ca := testCA(t)
	serverFiles := ca.issue(t, "audit.test", 2, true)
	cert, err := tls.LoadX509KeyPair(serverFiles.CertFile, serverFiles.KeyFile)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert})))
	service := &producerTestService{bindings: map[string]string{"spiffe://project.example/producer/alpha": "alpha", "spiffe://project.example/producer/beta": "beta"}}
	public.RegisterBaseAuditPortalPlusServer(srv, service)
	public.RegisterBaseAuditManagePlusServer(srv, &producerTestManageService{base: service})
	go srv.Serve(listener)
	t.Cleanup(srv.Stop)
	settings := ProducerConfig{CAFile: filepath.Join(ca.dir, "ca.pem"), ServerName: "audit.test", Tenants: map[string]TenantCredential{
		"alpha": ca.issue(t, "alpha", 3, false), "beta": ca.issue(t, "beta", 4, false),
	}}
	conf := testProducerConfig(t, listener.Addr().String(), settings)
	r, err := NewRuntime(conf, "base-example", nil)
	require.NoError(t, err)
	t.Cleanup(r.Close)
	require.Empty(t, r.UnscopedTenant())
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs("x-md-global-tenantid", "untrusted"))
	record := r.Record(ctx, DataPolicy{Service: "base-example", ActionPrefix: "example.item"}, "entity", "soft_delete.prepare")
	record.EventID = "same-event"
	record.Snapshot = `{"id":"entity"}`
	a, b := TenantRecord{TenantID: "alpha", Record: record}, TenantRecord{TenantID: "beta", Record: record}
	prepared, err := r.PrepareSoftDelete(ctx, []TenantRecord{a, b})
	require.NoError(t, err)
	require.Len(t, prepared, 2)
	require.Equal(t, "alpha/same-event", prepared[0].RecordID)
	require.Equal(t, "beta/same-event", prepared[1].RecordID)
	r.ConfirmSoftDelete(ctx, prepared)
	require.Zero(t, r.Dropped())
	_, err = r.PrepareSoftDelete(ctx, []TenantRecord{a, {TenantID: "unmapped", Record: record}})
	require.ErrorIs(t, err, ErrUnavailable)
	r.TryAppend(TenantRecord{TenantID: "unmapped", Record: record})
	r.TryAppend(TenantRecord{TenantID: "alpha", Record: r.Record(ctx, DataPolicy{Service: "base-example", ActionPrefix: "example.item"}, "entity", "update")})
	r.Close()
	require.EqualValues(t, 1, r.Dropped())
	for _, conn := range r.producer.connections {
		require.Equal(t, connectivity.Shutdown, conn.GetState())
	}
	service.mu.Lock()
	require.Len(t, service.appends, 3)
	require.ElementsMatch(t, []string{"alpha/same-event", "beta/same-event"}, service.confirms)
	service.mu.Unlock()

	settings.UnscopedTenant = "missing"
	_, err = NewRuntime(testProducerConfig(t, listener.Addr().String(), settings), "base-example", nil)
	require.ErrorIs(t, err, ErrUnavailable)
	settings.UnscopedTenant = "alpha"
	// 有效证书对应错误租户时，服务端拒绝，源方不能取得删除许可。
	settings.Tenants["alpha"], settings.Tenants["beta"] = settings.Tenants["beta"], settings.Tenants["alpha"]
	wrong, err := NewRuntime(testProducerConfig(t, listener.Addr().String(), settings), "base-example", nil)
	require.NoError(t, err)
	defer wrong.Close()
	require.Equal(t, "alpha", wrong.UnscopedTenant())
	_, err = wrong.PrepareSoftDelete(ctx, []TenantRecord{a})
	require.ErrorIs(t, err, ErrUnavailable)
	// 重复身份及遗漏 TLS 配置在初始化阶段失败。
	settings.Tenants["alpha"] = settings.Tenants["beta"]
	_, err = NewRuntime(testProducerConfig(t, listener.Addr().String(), settings), "base-example", nil)
	require.ErrorIs(t, err, ErrUnavailable)
	_, err = NewRuntime(&config.Config{}, "base-example", nil)
	require.ErrorIs(t, err, ErrUnavailable)
	service.mu.Lock()
	defer service.mu.Unlock()
	require.Len(t, service.appends, 3)
}

// TestProducerSharedTrustedConnection 验证不同租户的归档与确认共用一条内网连接。
func TestProducerSharedTrustedConnection(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	service := new(producerTestService)
	public.RegisterBaseAuditPortalPlusServer(srv, service)
	public.RegisterBaseAuditManagePlusServer(srv, &producerTestManageService{base: service})
	go srv.Serve(listener)
	t.Cleanup(srv.Stop)
	conf := &config.Config{Services: map[string]string{"base-audit": listener.Addr().String()}, Server: &config.Server{Name: "one", Env: "test"}}
	r, err := NewRuntime(conf, "base-example", nil)
	require.NoError(t, err)
	t.Cleanup(r.Close)
	require.Len(t, r.producer.connections, 1)
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs("x-md-global-tenantid", "forged"))
	record := r.Record(ctx, DataPolicy{Service: "base-example", ActionPrefix: "example.item"}, "entity", "soft_delete.prepare")
	record.EventID = "same"
	record.Snapshot = `{"id":"entity"}`
	tenants := []string{"alpha", strings.Repeat("b", 63)}
	events := []TenantRecord{{TenantID: tenants[0], Record: record}, {TenantID: tenants[1], Record: record}}
	prepared, err := r.PrepareSoftDelete(ctx, events)
	require.NoError(t, err)
	require.Len(t, prepared, 2)
	require.Equal(t, tenants[0]+"/same", prepared[0].RecordID)
	require.Equal(t, tenants[1]+"/same", prepared[1].RecordID)
	r.ConfirmSoftDelete(ctx, prepared)
	for _, tenant := range []string{"", " a", "b ", "a\nb", "租户", string([]byte{0xff}), tenants[1] + "a"} {
		_, err := r.PrepareSoftDelete(ctx, []TenantRecord{events[0], {TenantID: tenant, Record: record}})
		require.Error(t, err)
	}
	r.Close()
	require.Zero(t, r.Dropped())
	require.Equal(t, connectivity.Shutdown, r.producer.connections[0].GetState())
	require.ElementsMatch(t, []string{tenants[0] + "/same", tenants[1] + "/same"}, service.appends)
	require.ElementsMatch(t, service.appends, service.confirms)
	client, err := NewProducerClient(testProducerConfig(t, listener.Addr().String(), ProducerConfig{UnscopedTenant: "central"}), "base-example")
	require.NoError(t, err)
	defer client.Close()
	require.Equal(t, "central", client.unscopedTenant)

	// 验证管理控制面与 unscopedTenant 自动走 BaseAuditManagePlus 且不带 x-md-global-tenantid
	manageRuntime, err := NewRuntime(testProducerConfig(t, listener.Addr().String(), ProducerConfig{UnscopedTenant: "central"}), "base-example", nil)
	require.NoError(t, err)
	defer manageRuntime.Close()
	manageCtx := WithManagePlane(metadata.NewOutgoingContext(context.Background(), metadata.Pairs("x-md-global-tenantid", "forged")))
	manageRec := manageRuntime.Record(manageCtx, DataPolicy{Service: "base-example", ActionPrefix: "example.item"}, "entity-m", "soft_delete.prepare")
	manageRec.EventID = "manage-soft"
	manageRec.Snapshot = `{"id":"entity-m"}`
	managePrepared, err := manageRuntime.PrepareSoftDelete(manageCtx, []TenantRecord{{TenantID: "alpha", Record: manageRec}})
	require.NoError(t, err)
	manageRuntime.ConfirmSoftDelete(manageCtx, managePrepared)
	unscopedRec := manageRuntime.Record(context.Background(), DataPolicy{Service: "base-example", ActionPrefix: "example.cfg"}, "cfg-1", "update")
	unscopedRec.EventID = "unscoped-upd"
	manageRuntime.TryAppend(TenantRecord{TenantID: "central", Record: unscopedRec})
	manageRuntime.Close()
	service.mu.Lock()
	require.ElementsMatch(t, []string{"alpha/manage-soft", "central/unscoped-upd"}, service.manageAppends)
	require.ElementsMatch(t, []string{"alpha/manage-soft"}, service.manageConfirm)
	service.mu.Unlock()
}

// TestProducerRejectsMalformedSettings 保证不完整或拼错的证书配置在启动时被拒绝。
func TestProducerRejectsMalformedSettings(t *testing.T) {
	for _, raw := range []string{`{"auditProducer":null}`, `{"auditProducer":false}`, `{"AuditProducer":{}}`, `{"auditProducer":{"ca_file":"ca"}}`, `{"auditProducer":{"CAFILE":""}}`, `{"auditProducer":{"caFile":null}}`, `{"auditProducer":{"serverName":42}}`, `{"auditProducer":{"unscopedTenant":null}}`, `{"auditProducer":{"unscopedTenant":"租户"}}`, `{"auditProducer":{"unscopedTenant":" "}}`, `{"auditProducer":{"caFile":""}}`, `{"auditProducer":{"tenants":{}}}`, `{"auditProducer":{"tenants":[]}}`, `{"auditProducer":{"tenants":{"a":{}}}}`, `{"auditProducer":{"tenants":{"a":{"certFile":"x","keyFILE":"y"}}}}`, `{"auditProducer":{"tenants":{"a":{"certFile":null,"keyFile":"x"}}}}`} {
		t.Run(raw, func(t *testing.T) {
			extra := new(structpb.Struct)
			require.NoError(t, extra.UnmarshalJSON([]byte(raw)))
			client, err := NewProducerClient(&config.Config{Extra: extra, Services: map[string]string{"base-audit": "localhost:9120"}}, "base-example")
			require.ErrorIs(t, err, ErrUnavailable)
			require.Nil(t, client)
		})
	}
}

func TestReceiptsMustMatchStoragePolicy(t *testing.T) {
	archive := &Record{EventID: "delete", SourceDeploymentID: "order/main", Category: "data_retention", CaptureMode: "resource_snapshot", DeleteMode: "soft"}
	receipt := &Receipt{EventID: archive.EventID, SourceDeploymentID: archive.SourceDeploymentID, Status: "accepted", StorageTarget: "cloud"}
	require.False(t, validReceipts([]*Record{archive}, []*Receipt{receipt}))
	receipt.RecordID, receipt.Status, receipt.StorageTarget = "record", "stored", "database"
	require.True(t, validReceipts([]*Record{archive}, []*Receipt{receipt}))
	archive.DeleteMode = "hard"
	require.False(t, validReceipts([]*Record{archive}, []*Receipt{receipt}))
}

func TestRuntimeResolveTenant(t *testing.T) {
	networkRuntime := &Runtime{
		producer: &ProducerClient{
			unscopedTenant:      "platform-fallback",
			networkManageClient: public.NewBaseAuditManagePlusClient(nil),
		},
	}

	// 1. 显式业务资源租户始终优先
	manageCtx := auth.SetRestrictedTenantForTest(context.Background(), "1000")
	require.Equal(t, "tenant-biz", networkRuntime.ResolveTenant(manageCtx, "tenant-biz"))

	// 2. 无业务租户的管理面请求使用 IAM 验证通过的平台员工租户，且忽略伪造的入站租户头
	forgedManageCtx := WithManagePlane(meta.ForceInjectTenantID(context.Background(), "forged-tenant"))
	require.Equal(t, "platform-fallback", networkRuntime.ResolveTenant(forgedManageCtx, ""))
	staffManageCtx := auth.SetAuthForTest(WithManagePlane(context.Background()), &iam.AuthReply{
		Staff: &iam.StaffDetailReply{Id: "staff-1", TenantID: "1000"},
	})
	require.Equal(t, "1000", networkRuntime.ResolveTenant(staffManageCtx, ""))
	require.Equal(t, "1000", networkRuntime.ResolveTenant(manageCtx, ""))

	// 3. 后台启动或 Worker 无请求身份时回退到 unscopedTenant
	require.Equal(t, "platform-fallback", networkRuntime.ResolveTenant(context.Background(), ""))

	// 4. mTLS 模式下若上下文租户未配置独立工作负载证书，回退到已绑定证书的 unscopedTenant
	mtlsRuntime := &Runtime{
		producer: &ProducerClient{
			unscopedTenant: "central-cert",
			manageClients: map[string]public.BaseAuditManagePlusClient{
				"central-cert": public.NewBaseAuditManagePlusClient(nil),
			},
		},
	}
	require.Equal(t, "central-cert", mtlsRuntime.ResolveTenant(manageCtx, ""))
	mtlsRuntime.producer.manageClients["1000"] = public.NewBaseAuditManagePlusClient(nil)
	require.Equal(t, "1000", mtlsRuntime.ResolveTenant(manageCtx, ""))
}
