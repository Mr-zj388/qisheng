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
