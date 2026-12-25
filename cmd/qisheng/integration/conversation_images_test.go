package integration_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"io"
	"log/slog"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/modeltest"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/encoding/protojson"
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

func TestConversationImagesEndToEnd(t *testing.T) {
	dir := t.TempDir()
	var logBuf safeBuffer
	var reqMu sync.Mutex
	var upstreamBodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reqMu.Lock()
		upstreamBodies = append(upstreamBodies, string(body))
		reqMu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(string(body), `"image_url"`) {
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"看到了图片\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		} else {
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"纯文本回答\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		}
	}))
	defer upstream.Close()

	caller := &modeltest.Caller{}
	opts := plugintest.Options{
		CriticalPluginIDs: []string{"storage", "secrets", "egress", "agents", "conversations", "llmapi", "models", "projects", "server"},
		Logger:            slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if err := plugintest.Start(t, opts,
		plugintest.WithHelper("plugintest/storage", dir),
		plugintest.NewSecrets(),
		plugintest.NewEgress(),
		plugintest.WithHelper("agents", nil),
		plugintest.WithHelper("conversations", nil),
		plugintest.WithHelper("llmapi", nil),
		plugintest.WithHelper("models", nil),
		plugintest.WithHelper("projects", nil),
		caller,
	); err != nil {
		t.Fatal(err)
	}

	visionRef := caller.Register(t, upstream.URL)
	caller.SetCapabilities(t, visionRef, true, false, "{}")

	route := caller.Route(t, "conversations")
	var created conversationsv1.CreateConversationResponse
	postConversation(t, caller, route, "/api/conversations", "{}", http.StatusCreated, &created)
	convID := created.GetConversation().GetMetadata().GetId()
	convPath := "/api/conversations/" + convID

	// 1. 会话详情返回当前模型能力快照。
	detail := getConversationDetail(t, caller, route, convPath)
	if !detail.GetModelCapabilities().GetSupportsImageInput() {
		t.Fatalf("会话详情应返回 supportsImageInput=true，实际 %v", detail.GetModelCapabilities())
	}

	// 2. 上传 >4 MiB 大图经流式 HTTP 隧道，缩放去重落盘并经多跳只读句柄转授给假看图模型识别。
	largePNG := buildNoisyPNG(t, 1600, 1200)
	if len(largePNG) <= 4<<20 {
		t.Fatalf("测试大图应 >4 MiB，实际 %d", len(largePNG))
	}
	att1 := uploadImageAttachment(t, caller, route, convPath+"/attachments", "large.png", largePNG)
	if att1.GetId() == "" || att1.GetMimeType() != "image/png" || att1.GetSizeBytes() != int64(len(largePNG)) {
		t.Fatalf("上传响应异常: %v", att1)
	}

	// 同源读取原图与看图副本。
	origBytes, origCT := readAttachmentHTTP(t, caller, route, att1.GetUrl(), http.StatusOK)
	if !bytes.Equal(origBytes, largePNG) || origCT != "image/png" {
		t.Fatalf("同源原图内容或类型不符: len=%d ct=%s", len(origBytes), origCT)
	}
	viewBytes, viewCT := readAttachmentHTTP(t, caller, route, att1.GetUrl()+"?variant=view", http.StatusOK)
	if len(viewBytes) == 0 || len(viewBytes) > 4<<20 || (viewCT != "image/jpeg" && viewCT != "image/png") {
		t.Fatalf("看图副本不符合约束: len=%d ct=%s", len(viewBytes), viewCT)
	}

	// 重复图片上传去重：再上传同一大图，底层 files 目录中的内容文件数不变。
	filesRoot := filepath.Join(dir, "plugins", "conversations", "files")
	blobsBefore := countFilestoreBlobs(t, filesRoot)
	attDup := uploadImageAttachment(t, caller, route, convPath+"/attachments", "large-dup.png", largePNG)
	blobsAfter := countFilestoreBlobs(t, filesRoot)
	if blobsBefore != blobsAfter {
		t.Fatalf("重复上传同一图片应按内容哈希去重: before=%d after=%d", blobsBefore, blobsAfter)
	}
	// 删除未发送草稿成功，且因为 att1 仍引用，底层文件不受影响。
	deleteAttachmentHTTP(t, caller, route, attDup.GetUrl(), http.StatusOK)
	if countFilestoreBlobs(t, filesRoot) != blobsBefore {
		t.Fatalf("删除仍有引用的重复草稿不应误删底层文件")
	}

	// 3. 上传多帧 GIF 动图，转为单帧静态图并发送给假看图模型。
	gifBytes := buildAnimatedGIF(t)
	attGIF := uploadImageAttachment(t, caller, route, convPath+"/attachments", "anim.gif", gifBytes)
	gifView, gifViewCT := readAttachmentHTTP(t, caller, route, attGIF.GetUrl()+"?variant=view", http.StatusOK)
	if gifViewCT == "image/gif" || len(gifView) == 0 || len(gifView) > 4<<20 {
		t.Fatalf("GIF 应转为单帧静态看图副本: ct=%s len=%d", gifViewCT, len(gifView))
	}

	// 4. 非法格式与超大小拒绝。
	uploadImageAttachmentExpectError(t, caller, route, convPath+"/attachments", "evil.png", []byte("<svg></svg>"), http.StatusUnprocessableEntity)
	uploadImageAttachmentExpectError(t, caller, route, convPath+"/attachments", "huge.png", make([]byte, (20<<20)+1), http.StatusRequestEntityTooLarge)

	// 单条超 10 张拒绝。
	var eleven []string
	for range 11 {
		eleven = append(eleven, att1.GetId())
	}
	tooManyBody, _ := json.Marshal(map[string]any{"text": "太多图", "attachmentIds": eleven})
	postConversationExpectError(t, caller, route, convPath+"/ask", string(tooManyBody), http.StatusUnprocessableEntity, "VALIDATION_FAILED")

	// 5. 发送含大图和 GIF 的提问，假看图模型应收到两张看图副本的 base64。
	askPayload, _ := json.Marshal(map[string]any{
		"text":          "分析这两张图",
		"attachmentIds": []string{att1.GetId(), attGIF.GetId()},
	})
	var askResp conversationsv1.AskResponse
	postConversation(t, caller, route, convPath+"/ask", string(askPayload), http.StatusAccepted, &askResp)
	waitRunCompleted(t, caller, route, convPath, 1)

	// 已发送的附件不能被删除。
	deleteAttachmentHTTP(t, caller, route, att1.GetUrl(), http.StatusConflict)

	reqMu.Lock()
	firstModelReq := upstreamBodies[0]
	reqMu.Unlock()
	if !strings.Contains(firstModelReq, base64.StdEncoding.EncodeToString(viewBytes)) ||
		!strings.Contains(firstModelReq, base64.StdEncoding.EncodeToString(gifView)) {
		t.Fatalf("假看图模型未收到经多跳只读句柄转授的看图副本")
	}

	// 验证会话详情返回附件元数据且日志不包含任何只读句柄。
	detailAfter := getConversationDetail(t, caller, route, convPath)
	if len(detailAfter.GetAttachments()) != 2 {
		t.Fatalf("会话详情应返回 2 条附件元数据，实际 %d", len(detailAfter.GetAttachments()))
	}
	exported := exportConversationLog(t, caller, route, convPath+"/export")
	if !strings.Contains(exported, att1.GetId()) || !strings.Contains(exported, attGIF.GetId()) {
		t.Fatalf("会话日志应记录附件 ID")
	}
	if strings.Contains(exported, "handle") {
		t.Fatalf("会话日志疑似泄露只读句柄")
	}
	if logBuf.String() == "" {
		t.Fatalf("运行日志缓冲为空")
	}

	// 5.5 编辑提问可沿用已提交附件并附带新草稿图片。
	var questionItemID string
	for _, it := range detailAfter.GetItems() {
		if it.GetMessage().GetRole().String() == "MESSAGE_ROLE_USER" {
			questionItemID = it.GetId()
			break
		}
	}
	if questionItemID == "" {
		t.Fatal("未找到原提问条目 ID")
	}
	attEdit := uploadImageAttachment(t, caller, route, convPath+"/attachments", "edit.png", buildSmallPNG(t))
	editPayload, _ := json.Marshal(map[string]any{
		"itemId":        questionItemID,
		"text":          "编辑后的带图提问",
		"attachmentIds": []string{att1.GetId(), attEdit.GetId()},
	})
	var editResp conversationsv1.AskResponse
	postConversation(t, caller, route, convPath+"/edit", string(editPayload), http.StatusAccepted, &editResp)
	waitRunCompleted(t, caller, route, convPath, 2)

	// 6. 切换至不支持看图的模型：附带新图被拒且不入日志；纯文本提问时历史图片平滑降级。
	caller.SetCapabilities(t, visionRef, false, false, "{}")
	detailNoVision := getConversationDetail(t, caller, route, convPath)
	if detailNoVision.GetModelCapabilities().GetSupportsImageInput() {
		t.Fatalf("切换为非看图模型后详情能力应更新为 false")
	}
	attNew := uploadImageAttachment(t, caller, route, convPath+"/attachments", "new.png", buildSmallPNG(t))
	logBeforeReject := exportConversationLog(t, caller, route, convPath+"/export")
	rejectPayload, _ := json.Marshal(map[string]any{"text": "新图", "attachmentIds": []string{attNew.GetId()}})
	postConversationExpectError(t, caller, route, convPath+"/ask", string(rejectPayload), http.StatusUnprocessableEntity, "MODEL_VISION_UNSUPPORTED")
	if exportConversationLog(t, caller, route, convPath+"/export") != logBeforeReject {
		t.Fatalf("向不支持看图的模型附带新图被拒后不应写入会话日志")
	}

	// 历史含图，但本条是纯文本提问：应成功并降级历史图片为 [图片]。
	var askTextResp conversationsv1.AskResponse
	postConversation(t, caller, route, convPath+"/ask", `{"text":"继续聊"}`, http.StatusAccepted, &askTextResp)
	waitRunCompleted(t, caller, route, convPath, 3)
	reqMu.Lock()
	var textReq string
	for _, b := range upstreamBodies {
		if strings.Contains(b, "继续聊") {
			textReq = b
		}
	}
	reqMu.Unlock()
	if !strings.Contains(textReq, "[图片]") || strings.Contains(textReq, `"image_url"`) {
		t.Fatalf("非看图模型应将历史图片降级为 [图片] 占位，实际: %s", textReq)
	}
}

func TestConversationDraftAttachmentTTLCleanup(t *testing.T) {
	dir := t.TempDir()
	var convCfg yaml.Node
	if err := yaml.Unmarshal([]byte("draftAttachmentTtlMs: 200\n"), &convCfg); err != nil {
		t.Fatal(err)
	}
	caller := &modeltest.Caller{}
	opts := plugintest.Options{
		CriticalPluginIDs: []string{"storage", "secrets", "egress", "agents", "conversations", "llmapi", "models", "projects", "server"},
		ProfileConfig:     map[string]yaml.Node{"conversations": *convCfg.Content[0]},
	}
	if err := plugintest.Start(t, opts,
		plugintest.WithHelper("plugintest/storage", dir),
		plugintest.NewSecrets(),
		plugintest.NewEgress(),
		plugintest.WithHelper("agents", nil),
		plugintest.WithHelper("conversations", nil),
		plugintest.WithHelper("llmapi", nil),
		plugintest.WithHelper("models", nil),
		plugintest.WithHelper("projects", nil),
		caller,
	); err != nil {
		t.Fatal(err)
	}
	route := caller.Route(t, "conversations")
	var created conversationsv1.CreateConversationResponse
	postConversation(t, caller, route, "/api/conversations", "{}", http.StatusCreated, &created)
	convPath := "/api/conversations/" + created.GetConversation().GetMetadata().GetId()

	att := uploadImageAttachment(t, caller, route, convPath+"/attachments", "draft.png", buildSmallPNG(t))
	filesRoot := filepath.Join(dir, "plugins", "conversations", "files")
	if countFilestoreBlobs(t, filesRoot) != 1 {
		t.Fatalf("上传草稿后应存在 1 个内容文件")
	}

	// 等待草稿过期并被后台清理循环回收。
	deadline := time.Now().Add(5 * time.Second)
	for {
		w := httptest.NewRecorder()
		route.ServeHTTP(w, httptest.NewRequestWithContext(caller.UserContext(t.Context()), http.MethodGet, att.GetUrl(), nil))
		if w.Code == http.StatusNotFound && countFilestoreBlobs(t, filesRoot) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("过期草稿未被清理或底层文件未回收: http=%d blobs=%d", w.Code, countFilestoreBlobs(t, filesRoot))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestConversationImagesSurviveSQLiteDeleteAndRebuild(t *testing.T) {
	dir := t.TempDir()
	var reqMu sync.Mutex
	var upstreamBodies []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		reqMu.Lock()
		upstreamBodies = append(upstreamBodies, string(body))
		reqMu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"重建后依然看到图片\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()

	startPlugins := func(t *testing.T) (*modeltest.Caller, http.Handler) {
		t.Helper()
		caller := &modeltest.Caller{}
		opts := plugintest.Options{
			CriticalPluginIDs: []string{"storage", "secrets", "egress", "agents", "conversations", "llmapi", "models", "projects", "server"},
		}
		if err := plugintest.Start(t, opts,
			plugintest.WithHelper("plugintest/storage", dir),
			plugintest.NewSecrets(),
			plugintest.NewEgress(),
			plugintest.WithHelper("agents", nil),
			plugintest.WithHelper("conversations", nil),
			plugintest.WithHelper("llmapi", nil),
			plugintest.WithHelper("models", nil),
			plugintest.WithHelper("projects", nil),
			caller,
		); err != nil {
			t.Fatal(err)
		}
		return caller, caller.Route(t, "conversations")
	}

	var convID, convPath, questionItemID string
	var largeAttURL, smallAttURL, draftAttURL, largeAttID string
	var largePNG, largeViewBytes, smallPNG, smallViewBytes []byte

	// 第一阶段：上传大图（原图与看图副本分离）、小图和未发送草稿，提交前两张图片。
	t.Run("commit", func(t *testing.T) {
		caller, route := startPlugins(t)
		visionRef := caller.Register(t, upstream.URL)
		caller.SetCapabilities(t, visionRef, true, false, "{}")

		var created conversationsv1.CreateConversationResponse
		postConversation(t, caller, route, "/api/conversations", "{}", http.StatusCreated, &created)
		convID = created.GetConversation().GetMetadata().GetId()
		convPath = "/api/conversations/" + convID

		largePNG = buildNoisyPNG(t, 1600, 1200)
		attLarge := uploadImageAttachment(t, caller, route, convPath+"/attachments", "large.png", largePNG)
		largeAttID = attLarge.GetId()
		largeAttURL = attLarge.GetUrl()
		largeViewBytes, _ = readAttachmentHTTP(t, caller, route, largeAttURL+"?variant=view", http.StatusOK)

		smallPNG = buildSmallPNG(t)
		attSmall := uploadImageAttachment(t, caller, route, convPath+"/attachments", "small.png", smallPNG)
		smallAttURL = attSmall.GetUrl()
		smallViewBytes, _ = readAttachmentHTTP(t, caller, route, smallAttURL+"?variant=view", http.StatusOK)

		attDraft := uploadImageAttachment(t, caller, route, convPath+"/attachments", "draft.png", buildSmallPNG(t))
		draftAttURL = attDraft.GetUrl()

		askPayload, _ := json.Marshal(map[string]any{
			"text":          "提交两张图",
			"attachmentIds": []string{attLarge.GetId(), attSmall.GetId()},
		})
		var askResp conversationsv1.AskResponse
		postConversation(t, caller, route, convPath+"/ask", string(askPayload), http.StatusAccepted, &askResp)
		waitRunCompleted(t, caller, route, convPath, 1)

		// 验证 JSONL 落盘了不可变元数据且不泄露 handle。
		exported := exportConversationLog(t, caller, route, convPath+"/export")
		for _, field := range []string{`"originalHash"`, `"originalMimeType"`, `"originalSizeBytes"`, `"viewHash"`, `"viewMimeType"`, `"viewSizeBytes"`, `"widthPx"`, `"heightPx"`} {
			if !strings.Contains(exported, field) {
				t.Fatalf("JSONL 缺少不可变元数据字段 %s: %s", field, exported)
			}
		}
		if strings.Contains(exported, "handle") {
			t.Fatalf("JSONL 不得包含只读句柄字段: %s", exported)
		}

		// 验证 GET /api/conversations/{id} 对外响应不将内部哈希泄露给前端。
		detail := getConversationDetail(t, caller, route, convPath)
		for _, it := range detail.GetItems() {
			if it.GetMessage().GetRole().String() == "MESSAGE_ROLE_USER" {
				questionItemID = it.GetId()
				for _, part := range it.GetMessage().GetContent() {
					if img := part.GetImage(); img != nil {
						if img.GetOriginalHash() != "" || img.GetViewHash() != "" {
							t.Fatalf("会话详情不应向前端暴露内部存储哈希: %v", img)
						}
					}
				}
			}
		}
		if questionItemID == "" {
			t.Fatal("未找到已提交的提问条目 ID")
		}
	})

	// 删除 conversations 的 SQLite 数据库文件（保留 JSONL 与 files/）。
	removedDB := 0
	convDir := filepath.Join(dir, "plugins", "conversations")
	err := filepath.WalkDir(convDir, func(path string, d os.DirEntry, walkErr error) error {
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
		t.Fatalf("删除 conversations SQLite 数据库失败: %v", err)
	}
	if removedDB == 0 {
		t.Fatalf("未在 %s 找到待删除的 SQLite 数据库文件", convDir)
	}

	// 第二阶段：重启后从 JSONL 重建 SQLite 索引，验证原图/看图副本读取、DELETE 409、详情元数据以及后续 Ask/Edit 签发只读句柄。
	t.Run("rebuild_and_use", func(t *testing.T) {
		caller, route := startPlugins(t)

		// 1. 同源 GET 与 HEAD 读取原图及 ?variant=view 看图副本。
		gotLargeOrig, origCT := readAttachmentHTTP(t, caller, route, largeAttURL, http.StatusOK)
		if !bytes.Equal(gotLargeOrig, largePNG) || origCT != "image/png" {
			t.Fatalf("重建后大图原图读取异常: len=%d ct=%s", len(gotLargeOrig), origCT)
		}
		gotLargeView, viewCT := readAttachmentHTTP(t, caller, route, largeAttURL+"?variant=view", http.StatusOK)
		if !bytes.Equal(gotLargeView, largeViewBytes) || (viewCT != "image/jpeg" && viewCT != "image/png") {
			t.Fatalf("重建后大图看图副本读取异常: len=%d ct=%s", len(gotLargeView), viewCT)
		}
		headReq := httptest.NewRequestWithContext(caller.UserContext(t.Context()), http.MethodHead, largeAttURL+"?variant=view", nil)
		headRec := httptest.NewRecorder()
		route.ServeHTTP(headRec, headReq)
		if headRec.Code != http.StatusOK {
			t.Fatalf("重建后 HEAD 看图副本期望 200，实际 %d", headRec.Code)
		}
		gotSmallOrig, _ := readAttachmentHTTP(t, caller, route, smallAttURL, http.StatusOK)
		if !bytes.Equal(gotSmallOrig, smallPNG) {
			t.Fatalf("重建后小图原图读取不一致")
		}

		// 未发送草稿仅存于 SQLite，删库重启后不可读取。
		readAttachmentHTTP(t, caller, route, draftAttURL, http.StatusNotFound)

		// 2. 已提交附件受 DELETE 409 保护。
		deleteAttachmentHTTP(t, caller, route, largeAttURL, http.StatusConflict)
		deleteAttachmentHTTP(t, caller, route, smallAttURL, http.StatusConflict)

		// 3. 会话详情返回重建后的附件元数据。
		detail := getConversationDetail(t, caller, route, convPath)
		if len(detail.GetAttachments()) != 2 {
			t.Fatalf("重建后会话详情应返回 2 条已提交附件元数据，实际 %d", len(detail.GetAttachments()))
		}

		// 4. 后续纯文本 Ask 携带历史图片，成功签发只读句柄并经多跳转授给假看图模型。
		reqMu.Lock()
		beforeCount := len(upstreamBodies)
		reqMu.Unlock()
		var followResp conversationsv1.AskResponse
		postConversation(t, caller, route, convPath+"/ask", `{"text":"删库重建后追问"}`, http.StatusAccepted, &followResp)
		waitRunCompleted(t, caller, route, convPath, 2)

		reqMu.Lock()
		followBody := upstreamBodies[beforeCount]
		reqMu.Unlock()
		if !strings.Contains(followBody, base64.StdEncoding.EncodeToString(largeViewBytes)) ||
			!strings.Contains(followBody, base64.StdEncoding.EncodeToString(smallViewBytes)) {
			t.Fatalf("删库重建后后续 Ask 未能为历史图片签发只读句柄发送给看图模型")
		}

		// 5. Edit 复用重建后的历史已提交图片，同样可签发只读句柄并正常完成。
		reqMu.Lock()
		beforeEditCount := len(upstreamBodies)
		reqMu.Unlock()
		editPayload, _ := json.Marshal(map[string]any{
			"itemId":        questionItemID,
			"text":          "删库重建后编辑沿用旧图",
			"attachmentIds": []string{largeAttID},
		})
		var editResp conversationsv1.AskResponse
		postConversation(t, caller, route, convPath+"/edit", string(editPayload), http.StatusAccepted, &editResp)
		waitRunCompleted(t, caller, route, convPath, 3)

		reqMu.Lock()
		editBody := upstreamBodies[beforeEditCount]
		reqMu.Unlock()
		if !strings.Contains(editBody, base64.StdEncoding.EncodeToString(largeViewBytes)) {
			t.Fatalf("删库重建后 Edit 沿用历史已提交图片未能发送看图副本给模型")
		}
	})
}

func buildSmallPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	for y := range 16 {
		for x := range 16 {
			img.SetRGBA(x, y, color.RGBA{R: 200, G: 100, B: 50, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildNoisyPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	rng := rand.New(rand.NewPCG(3, 4))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i] = uint8(rng.Uint32())
		img.Pix[i+1] = uint8(rng.Uint32())
		img.Pix[i+2] = uint8(rng.Uint32())
		img.Pix[i+3] = 255
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	if err := enc.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildAnimatedGIF(t *testing.T) []byte {
	t.Helper()
	palette := color.Palette{color.RGBA{R: 255, A: 255}, color.RGBA{B: 255, A: 255}}
	f1 := image.NewPaletted(image.Rect(0, 0, 20, 20), palette)
	f2 := image.NewPaletted(image.Rect(0, 0, 20, 20), palette)
	for i := range f2.Pix {
		f2.Pix[i] = 1
	}
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{f1, f2}, Delay: []int{10, 10}}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildMultipartImage(t *testing.T, filename string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &body, mw.FormDataContentType()
}

func uploadImageAttachment(t *testing.T, caller *modeltest.Caller, route http.Handler, path, filename string, data []byte) *conversationsv1.Attachment {
	t.Helper()
	body, ct := buildMultipartImage(t, filename, data)
	req := httptest.NewRequestWithContext(caller.UserContext(t.Context()), http.MethodPost, path, body)
	req.Header.Set("Content-Type", ct)
	w := httptest.NewRecorder()
	route.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("上传图片失败: HTTP %d %s", w.Code, w.Body.String())
	}
	var envelope struct{ Data json.RawMessage }
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	var resp conversationsv1.UploadAttachmentResponse
	if err := protojson.Unmarshal(envelope.Data, &resp); err != nil {
		t.Fatal(err)
	}
	return resp.GetAttachment()
}

func uploadImageAttachmentExpectError(t *testing.T, caller *modeltest.Caller, route http.Handler, path, filename string, data []byte, wantCode int) {
	t.Helper()
	body, ct := buildMultipartImage(t, filename, data)
	req := httptest.NewRequestWithContext(caller.UserContext(t.Context()), http.MethodPost, path, body)
	req.Header.Set("Content-Type", ct)
	w := httptest.NewRecorder()
	route.ServeHTTP(w, req)
	if w.Code != wantCode {
		t.Fatalf("期望上传错误 HTTP %d，实际 %d: %s", wantCode, w.Code, w.Body.String())
	}
}

func readAttachmentHTTP(t *testing.T, caller *modeltest.Caller, route http.Handler, path string, wantCode int) ([]byte, string) {
	t.Helper()
	req := httptest.NewRequestWithContext(caller.UserContext(t.Context()), http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	route.ServeHTTP(w, req)
	if w.Code != wantCode {
		t.Fatalf("读取附件失败: 期望 HTTP %d，实际 %d %s", wantCode, w.Code, w.Body.String())
	}
	return w.Body.Bytes(), w.Header().Get("Content-Type")
}

func deleteAttachmentHTTP(t *testing.T, caller *modeltest.Caller, route http.Handler, path string, wantCode int) {
	t.Helper()
	req := httptest.NewRequestWithContext(caller.UserContext(t.Context()), http.MethodDelete, path, nil)
	w := httptest.NewRecorder()
	route.ServeHTTP(w, req)
	if w.Code != wantCode {
		t.Fatalf("删除附件期望 HTTP %d，实际 %d: %s", wantCode, w.Code, w.Body.String())
	}
}

func getConversationDetail(t *testing.T, caller *modeltest.Caller, route http.Handler, path string) *conversationsv1.GetConversationResponse {
	t.Helper()
	req := httptest.NewRequestWithContext(caller.UserContext(t.Context()), http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	route.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("读取会话详情失败: HTTP %d %s", w.Code, w.Body.String())
	}
	var envelope struct{ Data json.RawMessage }
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	var resp conversationsv1.GetConversationResponse
	if err := protojson.Unmarshal(envelope.Data, &resp); err != nil {
		t.Fatal(err)
	}
	return &resp
}

func postConversationExpectError(t *testing.T, caller *modeltest.Caller, route http.Handler, path, body string, wantCode int, wantErrCode string) {
	t.Helper()
	req := httptest.NewRequestWithContext(caller.UserContext(t.Context()), http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	route.ServeHTTP(w, req)
	if w.Code != wantCode {
		t.Fatalf("期望 HTTP %d，实际 %d: %s", wantCode, w.Code, w.Body.String())
	}
	if wantErrCode != "" && !strings.Contains(w.Body.String(), wantErrCode) {
		t.Fatalf("期望错误码 %s，实际 %s", wantErrCode, w.Body.String())
	}
}

func exportConversationLog(t *testing.T, caller *modeltest.Caller, route http.Handler, path string) string {
	t.Helper()
	req := httptest.NewRequestWithContext(caller.UserContext(t.Context()), http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	route.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("导出会话日志失败: HTTP %d", w.Code)
	}
	return w.Body.String()
}

func waitRunCompleted(t *testing.T, caller *modeltest.Caller, route http.Handler, convPath string, wantCompletedCount int) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		log := exportConversationLog(t, caller, route, convPath+"/export")
		if strings.Count(log, `"RUN_STATUS_COMPLETED"`) >= wantCompletedCount {
			return
		}
		if strings.Contains(log, `"RUN_STATUS_FAILED"`) {
			t.Fatalf("运行意外失败: %s", log)
		}
		if time.Now().After(deadline) {
			t.Fatalf("等待运行完成超时，当前日志: %s", log)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func countFilestoreBlobs(t *testing.T, filesRoot string) int {
	t.Helper()
	count := 0
	entries, err := os.ReadDir(filesRoot)
	if err != nil {
		return 0
	}
	for _, entry := range entries {
		if !entry.IsDir() || len(entry.Name()) != 2 {
			continue
		}
		sub, err := os.ReadDir(filepath.Join(filesRoot, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range sub {
			if !f.IsDir() && len(f.Name()) == 64 {
				count++
			}
		}
	}
	return count
}
