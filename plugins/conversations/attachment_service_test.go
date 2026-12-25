package conversations

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type stubPlugin struct {
	id           string
	storage      *storage.Client
	storageRPC   storagev1.StorageServiceClient
	filesDir     string
	db           *sqlite.DB
	host         sdk.Host
	openDB       bool
	provides     []*kernelv1.ServiceProvision
	dependencies []*kernelv1.ServiceDependency
}

func (p *stubPlugin) Manifest() *kernelv1.Manifest {
	deps := append([]*kernelv1.ServiceDependency{
		{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
	}, p.dependencies...)
	return &kernelv1.Manifest{
		Id: p.id, Version: "0.0.0",
		Provides:     p.provides,
		Dependencies: deps,
	}
}

func (p *stubPlugin) Start(ctx context.Context, host sdk.Host) error {
	conn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	rpc := storagev1.NewStorageServiceClient(conn)
	paths, err := rpc.GetPaths(ctx, &storagev1.GetPathsRequest{})
	if err != nil {
		return err
	}
	p.host = host
	p.storageRPC = rpc
	p.storage = storage.NewClient(rpc, host.Logger())
	p.filesDir = paths.GetFilesDir()
	if p.openDB {
		db, err := sqlite.Open(ctx, host, migrations)
		if err != nil {
			return err
		}
		p.db = db
	}
	return nil
}

func makeTestPNG(t *testing.T, w, h int, noisy bool) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	if noisy {
		rng := rand.New(rand.NewPCG(7, 9))
		for i := 0; i < len(img.Pix); i += 4 {
			img.Pix[i] = uint8(rng.Uint32())
			img.Pix[i+1] = uint8(rng.Uint32())
			img.Pix[i+2] = uint8(rng.Uint32())
			img.Pix[i+3] = 255
		}
	} else {
		for y := range h {
			for x := range w {
				img.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 120, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func newTestConversationService(t *testing.T, conv *stubPlugin, agentsClient agentsv1.AgentServiceClient) (*service, *session) {
	t.Helper()
	files, err := filestore.Open(conv.filesDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = files.Close() })
	s := &service{
		ctx:         t.Context(),
		host:        conv.host,
		runTimeout:  time.Minute,
		draftTTL:    defaultDraftAttachmentTTL,
		root:        filepath.Join(conv.filesDir, "sessions"),
		archive:     filepath.Join(conv.filesDir, "archived_sessions"),
		files:       files,
		storage:     conv.storage,
		db:          conv.db,
		logger:      slog.Default(),
		agents:      agentsClient,
		sessions:    make(map[string]*session),
		writeRecord: appendRecord,
	}
	current := &session{
		state: &conversationsv1.Conversation{
			Metadata: &conversationsv1.ConversationMetadata{Id: "conv-test"},
		},
	}
	return s, current
}

func TestIngestToolImagesStoresAndRevokesHandle(t *testing.T) {
	convPlug := &stubPlugin{id: "conversations", openDB: true}
	toolsPlug := &stubPlugin{id: "tools"}
	opts := plugintest.Options{CriticalPluginIDs: []string{"storage", "conversations", "tools"}}
	if err := plugintest.Start(t, opts, plugintest.NewStorage(t.TempDir()), convPlug, toolsPlug); err != nil {
		t.Fatal(err)
	}
	s, current := newTestConversationService(t, convPlug, nil)

	toolFiles, err := filestore.Open(toolsPlug.filesDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = toolFiles.Close() }()

	// 1. 成功路径：工具回传 >4 MiB 大图，落盘为 committed 附件，并立即回收入站句柄。
	largePNG := makeTestPNG(t, 1600, 1200, true) // > 4 MiB
	if len(largePNG) <= maxViewImageBytes {
		t.Fatalf("测试大图应 >4 MiB，实际 %d", len(largePNG))
	}
	hash, err := toolFiles.Put(bytes.NewReader(largePNG))
	if err != nil {
		t.Fatal(err)
	}
	scope := toolsPlug.storage.NewScope()
	defer scope.RevokeAll()
	grant, err := scope.Issue(t.Context(), hash, "conversations", 0)
	if err != nil {
		t.Fatal(err)
	}

	saved, err := s.ingestToolImages(t.Context(), current, []*toolsv1.ToolImage{
		{AttachmentId: "tool-img-1", MediaType: "image/png", Handle: grant.Handle},
	})
	if err != nil {
		t.Fatalf("ingestToolImages 失败: %v", err)
	}
	att := saved["tool-img-1"]
	if att == nil || att.GetStatus() != conversationsv1.AttachmentStatus_ATTACHMENT_STATUS_COMMITTED {
		t.Fatalf("工具图片应保存为 committed 附件: %v", att)
	}
	// 验证同源读取原图与看图副本都可用，且看图副本 <= 4 MiB。
	orig, err := s.openAttachment(t.Context(), current, att.GetId(), "original")
	if err != nil {
		t.Fatalf("打开工具图片原图失败: %v", err)
	}
	_ = orig.file.Close()
	view, err := s.openAttachment(t.Context(), current, att.GetId(), "view")
	if err != nil {
		t.Fatalf("打开工具图片看图副本失败: %v", err)
	}
	_ = view.file.Close()
	if view.sizeBytes > maxViewImageBytes {
		t.Fatalf("工具图片看图副本超过 4 MiB: %d", view.sizeBytes)
	}
	// 验证入站句柄已立即回收（不能再读）。
	if _, err := convPlug.storage.ReadBytes(t.Context(), grant.Handle, maxAttachmentBytes); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("工具图片落盘后入站句柄应立即失效，got %v", err)
	}

	// 2. 失败路径：第二张为非法文本，第一张和第二张句柄都必须被立即回收。
	badHash, err := toolFiles.Put(bytes.NewReader([]byte("not-an-image")))
	if err != nil {
		t.Fatal(err)
	}
	g1, err := scope.Issue(t.Context(), hash, "conversations", 0)
	if err != nil {
		t.Fatal(err)
	}
	g2, err := scope.Issue(t.Context(), badHash, "conversations", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ingestToolImages(t.Context(), current, []*toolsv1.ToolImage{
		{AttachmentId: "ok", MediaType: "image/png", Handle: g1.Handle},
		{AttachmentId: "bad", MediaType: "image/png", Handle: g2.Handle},
	}); err == nil {
		t.Fatal("非法工具图片应返回错误")
	}
	for _, h := range []string{g1.Handle, g2.Handle} {
		if _, err := convPlug.storage.ReadBytes(t.Context(), h, maxAttachmentBytes); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("失败路径后入站句柄应立即失效，got %v", err)
		}
	}
}

type fakeAdvanceStream struct {
	ctx  context.Context
	recv func() (*agentsv1.AdvanceRunResponse, error)
}

func (f *fakeAdvanceStream) Recv() (*agentsv1.AdvanceRunResponse, error) { return f.recv() }
func (f *fakeAdvanceStream) Header() (metadata.MD, error)                { return nil, nil }
func (f *fakeAdvanceStream) Trailer() metadata.MD                        { return nil }
func (f *fakeAdvanceStream) CloseSend() error                            { return nil }
func (f *fakeAdvanceStream) Context() context.Context                    { return f.ctx }
func (f *fakeAdvanceStream) SendMsg(any) error                           { return nil }
func (f *fakeAdvanceStream) RecvMsg(any) error                           { return nil }

type recordingAgentsClient struct {
	agentsv1.AgentServiceClient
	agentsStorage *storage.Client
	mu            sync.Mutex
	mode          string // "ok" | "fail" | "cancel"
	lastRoot      string
	lastChild     string
	cancelFunc    context.CancelFunc
}

func (c *recordingAgentsClient) AdvanceRun(ctx context.Context, req *agentsv1.AdvanceRunRequest, _ ...grpc.CallOption) (agentsv1.AgentService_AdvanceRunClient, error) {
	c.mu.Lock()
	mode := c.mode
	cancel := c.cancelFunc
	c.mu.Unlock()

	var root, child string
	for _, h := range req.GetImageHandles() {
		root = h.GetHandle()
		// 模拟 agents 转授给 models，验证根句柄吊销时会级联作废派生子句柄。
		res, err := c.agentsStorage.NewScope().Delegate(ctx, root, "models", 0)
		if err != nil {
			return nil, err
		}
		child = res.Handle
		break
	}
	c.mu.Lock()
	c.lastRoot = root
	c.lastChild = child
	c.mu.Unlock()

	done := false
	return &fakeAdvanceStream{
		ctx: ctx,
		recv: func() (*agentsv1.AdvanceRunResponse, error) {
			if done {
				return nil, io.EOF
			}
			done = true
			switch mode {
			case "fail":
				return nil, status.Error(codes.Unavailable, "模拟上游失败")
			case "cancel":
				if cancel != nil {
					cancel()
				}
				<-ctx.Done()
				return nil, ctx.Err()
			default:
				return &agentsv1.AdvanceRunResponse{Event: &commonv1.RunEvent{
					RunId: req.GetRunId(),
					Event: &commonv1.RunEvent_RunFinished{RunFinished: &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED}},
				}}, nil
			}
		},
	}, nil
}

func TestRootHandleRevocationAndQuotaAcrossMultiStepLoop(t *testing.T) {
	convPlug := &stubPlugin{id: "conversations", openDB: true}
	agentsPlug := &stubPlugin{id: "agents"}
	modelsPlug := &stubPlugin{id: "models"}
	opts := plugintest.Options{CriticalPluginIDs: []string{"storage", "conversations", "agents", "models"}}
	if err := plugintest.Start(t, opts, plugintest.NewStorage(t.TempDir()), convPlug, agentsPlug, modelsPlug); err != nil {
		t.Fatal(err)
	}
	agentsClient := &recordingAgentsClient{agentsStorage: agentsPlug.storage}
	s, current := newTestConversationService(t, convPlug, agentsClient)
	var logBuf safeBuffer
	s.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	// 上传 10 张小图作为测试附件。
	attIDs := make([]string, 0, maxAttachmentsPerMessage)
	for i := range maxAttachmentsPerMessage {
		raw := makeTestPNG(t, 16+i, 16, false)
		att, err := s.uploadAttachment(t.Context(), current, raw)
		if err != nil {
			t.Fatal(err)
		}
		attIDs = append(attIDs, att.GetId())
	}
	req := &agentsv1.AdvanceRunRequest{
		RunId: "run-quota",
		Items: []*commonv1.ConversationItem{userMessageWithAttachments("q-1", "看图", attIDs)},
	}
	run := &activeRun{id: "run-quota", supportsImageInput: true}

	// 1. 验证成功、失败、取消三条路径结束后，根句柄及派生给 models 的子句柄立即级联失效。
	for _, mode := range []string{"ok", "fail", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			agentsClient.mu.Lock()
			agentsClient.mode = mode
			agentsClient.lastRoot = ""
			agentsClient.lastChild = ""
			agentsClient.cancelFunc = cancel
			agentsClient.mu.Unlock()

			var out runOutput
			_, err := s.advanceAttempt(ctx, current, run, req, &out)
			if err != nil {
				t.Fatalf("advanceAttempt 意外错误: %v", err)
			}
			agentsClient.mu.Lock()
			root, child := agentsClient.lastRoot, agentsClient.lastChild
			agentsClient.mu.Unlock()
			if root == "" || child == "" {
				t.Fatalf("未记录到根句柄或子句柄")
			}
			if _, err := agentsPlug.storage.ReadBytes(t.Context(), root, maxViewImageBytes); status.Code(err) != codes.PermissionDenied {
				t.Fatalf("路径 %s 结束后根句柄应立即失效，got %v", mode, err)
			}
			if _, err := modelsPlug.storage.ReadBytes(t.Context(), child, maxViewImageBytes); status.Code(err) != codes.PermissionDenied {
				t.Fatalf("路径 %s 结束后派生子句柄应级联失效，got %v", mode, err)
			}
			logs := logBuf.String()
			if strings.Contains(logs, root) || strings.Contains(logs, child) {
				t.Fatalf("路径 %s 会话日志泄露只读文件句柄", mode)
			}
		})
	}

	// 2. 连续 120 步 × 10 张图 = 1200 次根句柄签发（+ 120 次派生），超过单拥有方 1024 配额上限。
	agentsClient.mu.Lock()
	agentsClient.mode = "ok"
	agentsClient.cancelFunc = nil
	agentsClient.mu.Unlock()
	for step := range 120 {
		var out runOutput
		res, err := s.advanceAttempt(t.Context(), current, run, req, &out)
		if err != nil || res.cause != nil || res.finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("第 %d 步带图调用失败（可能未及时吊销触发 1024 配额上限）: res=%v err=%v", step+1, fmt.Sprint(res), err)
		}
	}
}

func TestCommitDraftAttachmentsRejectsDeletedOrExpiredAndRollsBack(t *testing.T) {
	convPlug := &stubPlugin{id: "conversations", openDB: true}
	opts := plugintest.Options{CriticalPluginIDs: []string{"storage", "conversations"}}
	if err := plugintest.Start(t, opts, plugintest.NewStorage(t.TempDir()), convPlug); err != nil {
		t.Fatal(err)
	}
	s, current := newTestConversationService(t, convPlug, nil)
	convID := current.state.GetMetadata().GetId()

	// 1. 草稿在校验后被删除：整批提交必须失败并回滚同批次另一张有效草稿。
	attKeep, err := s.uploadAttachment(t.Context(), current, makeTestPNG(t, 16, 16, false))
	if err != nil {
		t.Fatal(err)
	}
	attDeleted, err := s.uploadAttachment(t.Context(), current, makeTestPNG(t, 18, 16, false))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.deleteDraftAttachment(t.Context(), current, attDeleted.GetId()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(logTimeFormat)
	if err := commitDraftAttachments(t.Context(), s.db, convID, []string{attKeep.GetId(), attDeleted.GetId()}, now); err != errAttachmentNotFound {
		t.Fatalf("包含已删除草稿时应返回 errAttachmentNotFound，got %v", err)
	}
	recKeep, found, err := findAttachment(t.Context(), s.db, convID, attKeep.GetId())
	if err != nil || !found {
		t.Fatalf("查询保留草稿失败: found=%v err=%v", found, err)
	}
	if recKeep.Status != attachmentStatusDraft {
		t.Fatalf("提交失败应回滚事务，保留草稿仍应为 draft，got %s", recKeep.Status)
	}

	// 2. 草稿在校验后已过期（expires_at <= committedAt）：必须失败并回滚。
	attExpired, err := s.uploadAttachment(t.Context(), current, makeTestPNG(t, 20, 16, false))
	if err != nil {
		t.Fatal(err)
	}
	future := time.Now().UTC().Add(2 * defaultDraftAttachmentTTL).Format(logTimeFormat)
	if err := commitDraftAttachments(t.Context(), s.db, convID, []string{attKeep.GetId(), attExpired.GetId()}, future); err != errAttachmentNotFound {
		t.Fatalf("包含已过期草稿时应返回 errAttachmentNotFound，got %v", err)
	}
	recExpired, found, err := findAttachment(t.Context(), s.db, convID, attExpired.GetId())
	if err != nil || !found {
		t.Fatalf("查询过期草稿失败: found=%v err=%v", found, err)
	}
	if recExpired.Status != attachmentStatusDraft {
		t.Fatalf("过期草稿不应被提交，got %s", recExpired.Status)
	}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestSaveImageAttachmentReclaimsOrphanBlobsOnInsertFailure(t *testing.T) {
	convPlug := &stubPlugin{id: "conversations", openDB: true}
	opts := plugintest.Options{CriticalPluginIDs: []string{"storage", "conversations"}}
	if err := plugintest.Start(t, opts, plugintest.NewStorage(t.TempDir()), convPlug); err != nil {
		t.Fatal(err)
	}
	s, _ := newTestConversationService(t, convPlug, nil)

	// 注入触发器：仅对 conversation_id = 'conv-fail' 的插入报错，模拟数据库写入失败。
	if _, err := s.db.Write.ExecContext(t.Context(), `
		CREATE TRIGGER fail_conv_insert
		BEFORE INSERT ON attachments
		WHEN NEW.conversation_id = 'conv-fail'
		BEGIN
			SELECT RAISE(ABORT, 'injected insert failure');
		END;
	`); err != nil {
		t.Fatalf("创建失败触发器失败: %v", err)
	}

	// 1. 数据库报错且无其他附件引用时：不死锁，且原图与看图副本物理文件均被回收。
	unreferencedPNG := makeTestPNG(t, 1600, 1200, true) // > 4 MiB，确保生成独立的 originalHash 与 viewHash
	processedUnref, err := processImage(t.Context(), unreferencedPNG)
	if err != nil {
		t.Fatal(err)
	}
	unrefOrigHash := sha256Hex(unreferencedPNG)
	unrefViewHash := sha256Hex(processedUnref.viewBytes)
	if unrefOrigHash == unrefViewHash {
		t.Fatal("测试夹具应生成不同的原图与看图副本哈希")
	}
	if _, err := s.saveImageAttachment(t.Context(), "conv-fail", attachmentSourceUser, attachmentStatusDraft, unreferencedPNG); err == nil {
		t.Fatal("数据库报错时 saveImageAttachment 应返回错误")
	}
	for name, h := range map[string]string{"original": unrefOrigHash, "view": unrefViewHash} {
		f, err := s.files.Open(h)
		if err == nil {
			_ = f.Close()
			t.Fatalf("插入失败后无引用的 %s 物理文件(%s)未被回收", name, h)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("检查 %s 物理文件失败: %v", name, err)
		}
	}

	// 2. 数据库报错但已有另一附件引用同一哈希文件时：不死锁，且绝不误删物理文件。
	sharedPNG := makeTestPNG(t, 1604, 1200, true)
	okSession := &session{
		state: &conversationsv1.Conversation{
			Metadata: &conversationsv1.ConversationMetadata{Id: "conv-ok"},
		},
	}
	existingAtt, err := s.uploadAttachment(t.Context(), okSession, sharedPNG)
	if err != nil {
		t.Fatalf("预先上传共享图片失败: %v", err)
	}
	if _, err := s.saveImageAttachment(t.Context(), "conv-fail", attachmentSourceUser, attachmentStatusDraft, sharedPNG); err == nil {
		t.Fatal("数据库报错时 saveImageAttachment 应返回错误")
	}
	for _, variant := range []string{"original", "view"} {
		opened, err := s.openAttachment(t.Context(), okSession, existingAtt.GetId(), variant)
		if err != nil {
			t.Fatalf("已有附件引用的 %s 物理文件被误删或无法读取: %v", variant, err)
		}
		_ = opened.file.Close()
	}

	// 3. 写盘后插库阶段上下文取消：不死锁，且仍通过 WithoutCancel 回收刚写入的未引用物理文件。
	cancelPNG := makeTestPNG(t, 1608, 1200, true)
	processedCancel, err := processImage(t.Context(), cancelPNG)
	if err != nil {
		t.Fatal(err)
	}
	cancelOrigHash := sha256Hex(cancelPNG)
	cancelViewHash := sha256Hex(processedCancel.viewBytes)

	// 占用 SQLite 唯一写连接，使 insertAttachment 阻塞等待，直到文件落盘后取消上下文。
	tx, err := s.db.Write.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	txReleased := false
	defer func() {
		if !txReleased {
			_ = tx.Rollback()
		}
	}()

	uploadCtx, cancelUpload := context.WithCancel(t.Context())
	defer cancelUpload()
	done := make(chan error, 1)
	go func() {
		_, err := s.saveImageAttachment(uploadCtx, "conv-cancel", attachmentSourceUser, attachmentStatusDraft, cancelPNG)
		done <- err
	}()

	// 等待两个物理文件均已写入磁盘，确保取消发生在 insertAttachment 阶段。
	deadline := time.Now().Add(5 * time.Second)
	for {
		f1, err1 := s.files.Open(cancelOrigHash)
		f2, err2 := s.files.Open(cancelViewHash)
		if err1 == nil {
			_ = f1.Close()
		}
		if err2 == nil {
			_ = f2.Close()
		}
		if err1 == nil && err2 == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("等待物理文件落盘超时")
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancelUpload()
	_ = tx.Rollback()
	txReleased = true

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("插库阶段取消应返回 context.Canceled，got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("插库取消后回收孤儿文件疑似死锁或超时")
	}

	for name, h := range map[string]string{"original": cancelOrigHash, "view": cancelViewHash} {
		f, err := s.files.Open(h)
		if err == nil {
			_ = f.Close()
			t.Fatalf("插库取消后无引用的 %s 物理文件(%s)未被回收", name, h)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("检查 %s 物理文件失败: %v", name, err)
		}
	}
}

type stubModelsClient struct {
	modelsv1.ModelServiceClient
}

func (stubModelsClient) GetDefaultModel(context.Context, *modelsv1.GetDefaultModelRequest, ...grpc.CallOption) (*modelsv1.GetDefaultModelResponse, error) {
	return nil, status.Error(codes.NotFound, "no default model")
}

func TestRebuildAttachmentsFromJournalIncludesToolResultsAndSkipsLegacy(t *testing.T) {
	dir := t.TempDir()
	var convID, userAttID, toolAttID string
	var userOrigPNG, userViewBytes, toolOrigPNG, toolViewBytes []byte

	// 第一阶段：写入用户图片附件与工具结果图片附件到 JSONL，同时混入一条旧格式（仅含 attachment_id）的记录。
	t.Run("write", func(t *testing.T) {
		convPlug := &stubPlugin{id: "conversations", openDB: true}
		toolsPlug := &stubPlugin{id: "tools"}
		opts := plugintest.Options{CriticalPluginIDs: []string{"storage", "conversations", "tools"}}
		if err := plugintest.Start(t, opts, plugintest.NewStorage(dir), convPlug, toolsPlug); err != nil {
			t.Fatal(err)
		}
		s, _ := newTestConversationService(t, convPlug, nil)
		if err := os.MkdirAll(s.root, 0o700); err != nil {
			t.Fatal(err)
		}
		convID = "01950000-0000-7000-8000-000000000001"
		current := &session{
			path:  filepath.Join(s.root, convID+".jsonl"),
			state: &conversationsv1.Conversation{},
		}
		current.lockWrite()
		if err := s.append(current, &conversationsv1.ConversationEvent{
			Type: "metadata",
			Content: &conversationsv1.ConversationEvent_Metadata{
				Metadata: &conversationsv1.ConversationMetadata{
					Id:   convID,
					Type: conversationsv1.ConversationType_CONVERSATION_TYPE_GENERAL,
				},
			},
		}, true); err != nil {
			current.unlockWrite()
			t.Fatal(err)
		}
		current.unlockWrite()

		// 1. 用户上传 >4 MiB 大图并提交写入 JSONL。
		userOrigPNG = makeTestPNG(t, 1600, 1200, true)
		userAtt, err := s.uploadAttachment(t.Context(), current, userOrigPNG)
		if err != nil {
			t.Fatal(err)
		}
		userAttID = userAtt.GetId()
		userRec, found, err := findAttachment(t.Context(), s.db, convID, userAttID)
		if err != nil || !found {
			t.Fatalf("查询用户附件失败: found=%v err=%v", found, err)
		}
		if err := commitDraftAttachments(t.Context(), s.db, convID, []string{userAttID}, time.Now().UTC().Format(logTimeFormat)); err != nil {
			t.Fatal(err)
		}
		openedView, err := s.openAttachment(t.Context(), current, userAttID, "view")
		if err != nil {
			t.Fatal(err)
		}
		userViewBytes, err = io.ReadAll(openedView.file)
		_ = openedView.file.Close()
		if err != nil {
			t.Fatal(err)
		}

		questionRecord := &conversationsv1.ConversationEvent{
			Type:  "question",
			RunId: "run-1",
			Content: &conversationsv1.ConversationEvent_Question{
				Question: &conversationsv1.Question{
					Type: conversationsv1.QuestionType_QUESTION_TYPE_NORMAL,
					Item: userMessageWithImageRefs("item-q1", "请看图", []*commonv1.ImageReference{
						userRec.toImageReference(),
						// 模拟历史旧 JSONL：仅有 attachment_id，缺少不可变元数据。
						{AttachmentId: "01950000-0000-7000-8000-000000000099"},
					}),
				},
			},
		}
		current.lockWrite()
		if err := s.append(current, questionRecord, false); err != nil {
			current.unlockWrite()
			t.Fatal(err)
		}
		current.unlockWrite()

		// 验证浏览器 SSE 脱敏：不泄露 originalHash / viewHash，且不污染原记录。
		browserEvent := sessionEventForBrowser(questionRecord)
		browserRef := browserEvent.GetQuestion().GetItem().GetMessage().GetContent()[1].GetImage()
		if browserRef.GetAttachmentId() != userAttID || browserRef.GetOriginalHash() != "" || browserRef.GetViewHash() != "" {
			t.Fatalf("SSE 浏览器脱敏未清除内部元数据: %v", browserRef)
		}
		if questionRecord.GetQuestion().GetItem().GetMessage().GetContent()[1].GetImage().GetOriginalHash() == "" {
			t.Fatal("SSE 脱敏不应修改原始事件对象")
		}

		// 2. 工具结果图片经 ingestToolImages 落盘，并通过 applyRunEvent 以仅含 AttachmentId 的 ToolResultItem 写入 JSONL。
		toolFiles, err := filestore.Open(toolsPlug.filesDir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = toolFiles.Close() }()
		toolOrigPNG = makeTestPNG(t, 1604, 1200, true)
		toolHash, err := toolFiles.Put(bytes.NewReader(toolOrigPNG))
		if err != nil {
			t.Fatal(err)
		}
		toolScope := toolsPlug.storage.NewScope()
		defer toolScope.RevokeAll()
		grant, err := toolScope.Issue(t.Context(), toolHash, "conversations", 0)
		if err != nil {
			t.Fatal(err)
		}
		saved, err := s.ingestToolImages(t.Context(), current, []*toolsv1.ToolImage{
			{AttachmentId: "tool-src-1", MediaType: "image/png", Handle: grant.Handle},
		})
		if err != nil {
			t.Fatal(err)
		}
		toolAttID = saved["tool-src-1"].GetId()
		openedToolView, err := s.openAttachment(t.Context(), current, toolAttID, "view")
		if err != nil {
			t.Fatal(err)
		}
		toolViewBytes, err = io.ReadAll(openedToolView.file)
		_ = openedToolView.file.Close()
		if err != nil {
			t.Fatal(err)
		}

		run := &activeRun{id: "run-1", output: &runOutput{}}
		toolEvent := &commonv1.RunEvent{
			RunId: "run-1",
			Event: &commonv1.RunEvent_ItemCompleted{
				ItemCompleted: &commonv1.ConversationItem{
					Id:     "item-tool-1",
					Status: commonv1.ItemStatus_ITEM_STATUS_COMPLETED,
					Content: &commonv1.ConversationItem_ToolResult{
						ToolResult: &commonv1.ToolResultItem{
							CallId: "call-1",
							Content: []*commonv1.MessageContent{{
								Content: &commonv1.MessageContent_Image{
									Image: &commonv1.ImageReference{AttachmentId: toolAttID},
								},
							}},
						},
					},
				},
			},
		}
		if err := s.applyRunEvent(t.Context(), current, run, toolEvent); err != nil {
			t.Fatalf("applyRunEvent 写入工具结果图片失败: %v", err)
		}
		if err := s.stop(); err != nil {
			t.Fatal(err)
		}
	})

	// 删除 conversations 的全部 SQLite 数据库文件（保留 JSONL 与 files/ 内容文件）。
	removedDB := 0
	err := filepath.WalkDir(filepath.Join(dir, "plugins", "conversations"), func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.Contains(d.Name(), ".db") {
			if err := os.Remove(path); err != nil {
				return err
			}
			removedDB++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("删除 SQLite 文件失败: %v", err)
	}
	if removedDB == 0 {
		t.Fatal("未找到待删除的 SQLite 数据库文件")
	}

	// 第二阶段：重启并调用 loadSessions 从 JSONL 重建 SQLite 索引。
	t.Run("rebuild", func(t *testing.T) {
		convPlug := &stubPlugin{id: "conversations", openDB: true}
		agentsPlug := &stubPlugin{id: "agents"}
		modelsPlug := &stubPlugin{id: "models"}
		opts := plugintest.Options{CriticalPluginIDs: []string{"storage", "conversations", "agents", "models"}}
		if err := plugintest.Start(t, opts, plugintest.NewStorage(dir), convPlug, agentsPlug, modelsPlug); err != nil {
			t.Fatal(err)
		}
		agentsClient := &recordingAgentsClient{agentsStorage: agentsPlug.storage}
		s, _ := newTestConversationService(t, convPlug, agentsClient)
		var logBuf safeBuffer
		s.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

		if err := s.loadSessions(t.Context()); err != nil {
			t.Fatalf("删库后 loadSessions 重建索引失败: %v", err)
		}
		if !strings.Contains(logBuf.String(), "01950000-0000-7000-8000-000000000099") {
			t.Fatalf("旧格式缺少元数据的 ImageReference 应记告警跳过，实际日志: %s", logBuf.String())
		}
		current, err := s.findSession(convID)
		if err != nil {
			t.Fatalf("重建后未找到会话: %v", err)
		}

		// 验证用户附件和工具结果附件均被重建为 committed，且宽高、原图与看图副本均可读取、DELETE 返回 409。
		cases := []struct {
			name     string
			id       string
			source   string
			wantW    int32
			wantH    int32
			wantOrig []byte
			wantView []byte
		}{
			{name: "user", id: userAttID, source: attachmentSourceUser, wantW: 1600, wantH: 1200, wantOrig: userOrigPNG, wantView: userViewBytes},
			{name: "tool", id: toolAttID, source: attachmentSourceTool, wantW: 1604, wantH: 1200, wantOrig: toolOrigPNG, wantView: toolViewBytes},
		}
		for _, tc := range cases {
			rec, found, err := findAttachment(t.Context(), s.db, convID, tc.id)
			if err != nil || !found {
				t.Fatalf("%s 附件未重建到 SQLite: found=%v err=%v", tc.name, found, err)
			}
			if rec.Status != attachmentStatusCommitted || rec.Source != tc.source {
				t.Fatalf("%s 附件重建状态或来源不符: status=%s source=%s", tc.name, rec.Status, rec.Source)
			}
			if rec.Width <= 0 || rec.Height <= 0 || rec.Width != tc.wantW || rec.Height != tc.wantH {
				t.Fatalf("%s 附件重建宽高不符: got %dx%d want %dx%d", tc.name, rec.Width, rec.Height, tc.wantW, tc.wantH)
			}
			orig, err := s.openAttachment(t.Context(), current, tc.id, "original")
			if err != nil {
				t.Fatalf("重建后读取 %s 原图失败: %v", tc.name, err)
			}
			gotOrig, _ := io.ReadAll(orig.file)
			_ = orig.file.Close()
			if !bytes.Equal(gotOrig, tc.wantOrig) {
				t.Fatalf("重建后 %s 原图字节不一致", tc.name)
			}
			view, err := s.openAttachment(t.Context(), current, tc.id, "view")
			if err != nil {
				t.Fatalf("重建后读取 %s 看图副本失败: %v", tc.name, err)
			}
			gotView, _ := io.ReadAll(view.file)
			_ = view.file.Close()
			if !bytes.Equal(gotView, tc.wantView) {
				t.Fatalf("重建后 %s 看图副本字节不一致", tc.name)
			}
			if err := s.deleteDraftAttachment(t.Context(), current, tc.id); err != errAttachmentCommitted {
				t.Fatalf("重建后删除已提交 %s 附件应返回 errAttachmentCommitted，got %v", tc.name, err)
			}
		}

		// 验证对外 getConversation 返回的工具结果条目已脱敏，不泄露内部原图/看图副本哈希。
		s.models = stubModelsClient{}
		detail, err := s.getConversation(t.Context(), current)
		if err != nil {
			t.Fatalf("重建后 getConversation 失败: %v", err)
		}
		checkedToolRef := false
		for _, it := range detail.GetItems() {
			for _, part := range it.GetToolResult().GetContent() {
				if img := part.GetImage(); img != nil {
					checkedToolRef = true
					if img.GetAttachmentId() != toolAttID || img.GetOriginalHash() != "" || img.GetViewHash() != "" {
						t.Fatalf("getConversation 工具结果条目未脱敏内部哈希: %v", img)
					}
				}
			}
		}
		if !checkedToolRef {
			t.Fatal("getConversation 未返回工具结果图片条目")
		}

		// 验证 conversations 索引序号已最新但 attachments 表缺失已提交附件时，重启 loadSessions 仍会按附件计数差值补建。
		if _, err := s.db.Write.ExecContext(t.Context(), `DELETE FROM attachments WHERE conversation_id = ?`, convID); err != nil {
			t.Fatalf("清空 attachments 表失败: %v", err)
		}
		s2, _ := newTestConversationService(t, convPlug, agentsClient)
		if err := s2.loadSessions(t.Context()); err != nil {
			t.Fatalf("仅缺失 attachments 行时 loadSessions 补建失败: %v", err)
		}
		for _, id := range []string{userAttID, toolAttID} {
			if _, found, err := findAttachment(t.Context(), s2.db, convID, id); err != nil || !found {
				t.Fatalf("conversations 索引已最新但缺失附件行时未能补建附件 %s: found=%v err=%v", id, found, err)
			}
		}

		// 验证重建后对用户图片和工具结果图片均可正常签发只读根句柄，并在尝试结束后立即回收。
		req := &agentsv1.AdvanceRunRequest{
			RunId: "run-after-rebuild",
			Items: []*commonv1.ConversationItem{
				userMessageWithAttachments("q-rebuilt", "继续看图", []string{userAttID}),
				{
					Id:     "tr-rebuilt",
					Status: commonv1.ItemStatus_ITEM_STATUS_COMPLETED,
					Content: &commonv1.ConversationItem_ToolResult{
						ToolResult: &commonv1.ToolResultItem{
							CallId: "call-1",
							Content: []*commonv1.MessageContent{{
								Content: &commonv1.MessageContent_Image{
									Image: &commonv1.ImageReference{AttachmentId: toolAttID},
								},
							}},
						},
					},
				},
			},
		}
		var out runOutput
		res, err := s.advanceAttempt(t.Context(), current, &activeRun{id: "run-after-rebuild", supportsImageInput: true}, req, &out)
		if err != nil || res.cause != nil || res.finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("重建后签发只读句柄调用模型失败: res=%v err=%v", res, err)
		}
		agentsClient.mu.Lock()
		root, child := agentsClient.lastRoot, agentsClient.lastChild
		agentsClient.mu.Unlock()
		if root == "" || child == "" {
			t.Fatal("重建后未签发或转授只读句柄")
		}
		if _, err := agentsPlug.storage.ReadBytes(t.Context(), root, maxViewImageBytes); status.Code(err) != codes.PermissionDenied {
			t.Fatalf("重建后调用结束根句柄应立即回收，got %v", err)
		}
	})
}
