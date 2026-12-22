package tools_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestSpill(t *testing.T) {
	dir := t.TempDir()
	full := "头部" + strings.Repeat("甲乙😀a", 460000) + "尾部"
	var hash string
	t.Run("头尾预算", func(t *testing.T) {
		p := static("demo", definition("demo_text"))
		p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, req *toolsv1.Execution) error {
			text := full
			switch req.GetCallId() {
			case "exact":
				text = strings.Repeat("中", 12000)
			case "ascii":
				text = strings.Repeat("a", 48000)
			case "above":
				text = strings.Repeat("中", 12001)
			}
			for len(text) > 0 {
				// 小帧跨越内联预算，同时覆盖切换到落盘前的缓冲区与尾部滑动。
				size := min(16<<10, len(text))
				for size < len(text) && !utf8.RuneStart(text[size]) {
					size--
				}
				if err := stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: text[:size]}}); err != nil {
					return err
				}
				text = text[size:]
			}
			return nil
		}
		client := start(t, dir, p)
		for _, id := range []string{"exact", "ascii", "above", "large"} {
			c := call("demo_text")
			c.CallId = id
			response, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: c})
			if err != nil || response.GetResult() == nil {
				t.Fatal(err)
			}
			ref := response.GetSpill()
			if id == "exact" || id == "ascii" {
				if entries, err := os.ReadDir(filepath.Join(dir, "plugins", "tools", "files")); err != nil || len(entries) != 0 {
					t.Fatalf("预算内不应写文件 %v，%v", entries, err)
				}
				if ref != nil {
					t.Fatalf("恰在预算内不应截断 %v", ref)
				}
				continue
			}
			if ref == nil || ref.GetOmittedTokens() <= 0 {
				t.Fatal("缺少截断引用")
			}
			text := response.GetResult().GetContent()[0].GetText().GetText()
			units := 0
			for _, r := range text {
				units++
				if r >= 128 {
					units += 3
				}
			}
			if units > 48000 || !strings.Contains(text, ref.GetHash()) || !strings.Contains(text, "截断") {
				t.Fatalf("截断提示或长度不符 %d", units)
			}
			if id == "large" {
				hash = ref.GetHash()
				if hash != fmt.Sprintf("%x", sha256.Sum256([]byte(full))) || ref.GetSizeBytes() != int64(len(full)) || !strings.HasPrefix(text, "头部甲乙") || !strings.HasSuffix(text, "😀a尾部") {
					t.Fatalf("引用或正文不符 %v", ref)
				}
			}
		}
	})
	if hash == "" {
		return
	}
	t.Run("重启后跨帧读回全文", func(t *testing.T) {
		client := start(t, dir)
		stream, err := client.ReadSpill(t.Context(), &toolsv1.ReadSpillRequest{Hash: hash})
		if err != nil {
			t.Fatal(err)
		}
		var got strings.Builder
		for {
			part, err := stream.Recv()
			if err == io.EOF {
				break
			}
			if err != nil || proto.Size(part) > 256<<10 {
				t.Fatalf("分块 %d，%v", proto.Size(part), err)
			}
			got.Write(part.GetData())
		}
		if got.String() != full {
			t.Fatalf("读回 %d 字节", got.Len())
		}
		file := filepath.Join(dir, "plugins", "tools", "files", hash[:2], hash)
		if err := os.WriteFile(file, []byte("损坏的工具全文"), 0o600); err != nil {
			t.Fatal(err)
		}
		damaged, err := client.ReadSpill(t.Context(), &toolsv1.ReadSpillRequest{Hash: hash})
		if err == nil {
			_, err = damaged.Recv()
		}
		if status.Code(err) != codes.DataLoss {
			t.Fatalf("损坏的全文应返回 DataLoss，得到 %v", err)
		}
		for _, bad := range []string{"../../private", strings.Repeat("a", 64)} {
			s, err := client.ReadSpill(t.Context(), &toolsv1.ReadSpillRequest{Hash: bad})
			if err == nil {
				_, err = s.Recv()
			}
			if status.Code(err) != codes.InvalidArgument && status.Code(err) != codes.NotFound {
				t.Fatalf("无效引用 %v", err)
			}
		}
	})
}

func TestSpillFailureReturnsInternalError(t *testing.T) {
	dir := t.TempDir()
	text := strings.Repeat("中", 12001)
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
	p := static("demo", definition("demo_text"))
	p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
		return stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: text}})
	}
	var log bytes.Buffer
	t.Cleanup(func() {
		if !strings.Contains(log.String(), "保存工具全文") || !strings.Contains(log.String(), "哈希子目录 "+hash[:2]) {
			t.Error("日志未保留全文落盘失败的具体原因")
		}
	})
	client := &observer{}
	opts := plugintest.Options{
		CriticalPluginIDs: []string{"storage", "tools", "server", "demo"},
		Logger:            slog.New(slog.NewTextHandler(&log, nil)),
	}
	if err := plugintest.Start(t, opts, p, plugintest.NewStorage(dir), plugintest.WithHelper("tools", nil), client); err != nil {
		t.Fatal(err)
	}
	// 用普通文件占住全文的哈希子目录，让真实 Put 在读完后无法发布文件。
	if err := os.WriteFile(filepath.Join(dir, "plugins", "tools", "files", hash[:2]), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: call("demo_text")})
	if app, ok := errs.FromGRPC(err); !ok || app.Code != "INTERNAL_ERROR" || app.GRPCCode != codes.Internal || strings.Contains(app.Message, "哈希子目录") {
		t.Errorf("调用方应只收到统一内部错误，得到 %v", err)
	}
}

func TestCallToolRejectsOversizedOutput(t *testing.T) {
	dir := t.TempDir()
	p := mcp(external("large"))
	p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
		frame := &toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: strings.Repeat("x", 1<<20)}}
		for range 64 {
			if err := stream.Send(frame); err != nil {
				return err
			}
		}
		return stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: "!"}})
	}
	client := start(t, dir, p)
	_, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: call("mcp__my_server__large")})
	if app, ok := errs.FromGRPC(err); !ok || app.Code != "TOOL_OUTPUT_TOO_LARGE" || app.GRPCCode != codes.ResourceExhausted || app.HTTPStatus != 502 {
		t.Fatalf("64 MiB 加一字节应返回受控超限错误，得到 %v", err)
	}
	files, err := os.ReadDir(filepath.Join(dir, "plugins", "tools", "files"))
	if err != nil || len(files) != 0 {
		t.Fatalf("超限后不应保留全文或临时文件，%v，%v", files, err)
	}
}

func TestCallToolPreservesOutputTooLarge(t *testing.T) {
	const handle = "private-blob-handle"
	st, err := status.New(codes.ResourceExhausted, "输出过大 "+handle).WithDetails(&errdetails.ErrorInfo{
		Reason: "TOOL_OUTPUT_TOO_LARGE", Domain: "provider",
		Metadata: map[string]string{"handle": handle, "http_status": "400"},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := static("demo", definition("demo_text"))
	p.run = func(_ toolsv1.ToolProvider_ExecuteToolServer, start *toolsv1.Execution) error {
		if start.CallId == "wrong-status" {
			// 提供方的状态和元数据都不能覆盖本地超限错误的约定。
			return errs.New("TOOL_OUTPUT_TOO_LARGE", 400, codes.InvalidArgument, handle)
		}
		return st.Err()
	}
	client := start(t, t.TempDir(), p)
	_, err = client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: call("demo_text")})
	app, ok := errs.FromGRPC(err)
	if !ok || app.Code != "TOOL_OUTPUT_TOO_LARGE" || app.GRPCCode != codes.ResourceExhausted || app.HTTPStatus != 502 {
		t.Fatal("工具输出超限的业务码或状态丢失")
	}
	got := status.Convert(err)
	if strings.Contains(got.Message(), handle) || len(got.Details()) != 1 {
		t.Fatal("工具输出超限错误应只保留受控文案和一条业务详情")
	}
	info, ok := got.Details()[0].(*errdetails.ErrorInfo)
	if !ok || len(info.GetMetadata()) != 1 || info.GetMetadata()["http_status"] != "502" {
		t.Fatal("工具输出超限错误透传了提供方元数据")
	}
	mismatched := call("demo_text")
	mismatched.CallId = "wrong-status"
	_, err = client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: mismatched})
	if app, ok := errs.FromGRPC(err); !ok || app.Code != "TOOL_OUTPUT_TOO_LARGE" || app.GRPCCode != codes.ResourceExhausted || app.HTTPStatus != 502 || strings.Contains(app.Message, handle) {
		t.Fatalf("提供方的状态不应覆盖本地超限错误，得到 %v", err)
	}
}

func TestInterruptedSpill(t *testing.T) {
	for _, failure := range []codes.Code{codes.Aborted, codes.Canceled} {
		t.Run(failure.String(), func(t *testing.T) {
			dir := t.TempDir()
			files := filepath.Join(dir, "plugins", "tools", "files")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			p := web()
			var started atomic.Bool
			p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
				for range 8 {
					frame := &toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: strings.Repeat("中", 12000)}}
					if err := stream.Send(frame); err != nil {
						return err
					}
				}
				// 已知目标的确认帧保证 tools 已消费前面的正文，这时提供方还没有结束流。
				if err := stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Destination{Destination: secretURL}}); err != nil {
					return err
				}
				if _, err := stream.Recv(); err != nil {
					return err
				}
				entries, err := os.ReadDir(files)
				if err != nil {
					return err
				}
				if len(entries) == 1 && !entries[0].IsDir() {
					// Windows 的目录项长度在写句柄关闭前可能未刷新，直接读文件核对。
					data, err := os.ReadFile(filepath.Join(files, entries[0].Name()))
					if err != nil {
						return err
					}
					started.Store(strings.HasPrefix(string(data), strings.Repeat("中", 24000)))
				}
				if failure == codes.Canceled {
					cancel()
					<-stream.Context().Done()
					return stream.Context().Err()
				}
				return status.Error(codes.Aborted, "提供方中断")
			}
			client := start(t, dir, p)
			_, err := client.CallTool(ctx, &toolsv1.CallToolRequest{Call: fetch(secretURL), Context: &toolsv1.ApprovalContext{KnownUrls: []string{secretURL}}})
			if status.Code(err) != failure {
				t.Fatalf("中断应返回 %v，实际 %v", failure, err)
			}
			if !started.Load() {
				t.Error("超出预算后未在流结束前增量写入临时文件")
			}
			deadline := time.Now().Add(3 * time.Second)
			for {
				entries, err := os.ReadDir(files)
				if err != nil {
					t.Fatal(err)
				}
				if len(entries) == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("中断后仍有文件 %v", entries)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestMalformedToolText(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"连续非法字节", strings.Repeat("\xff", 12001), strings.Repeat("\uFFFD", 12001)},
		{"混合多字节文本", "首" + strings.Repeat("a中\xff😀", 6500) + "尾", "首" + strings.Repeat("a中\uFFFD😀", 6500) + "尾"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := static("demo", definition("demo_text"))
			p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
				return stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: tc.raw}})
			}
			client := start(t, t.TempDir(), p)
			result, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: call("demo_text")})
			if os.Getenv("QISHENG_PLUGIN_MODE") == "out_of_process" {
				// 进程外的 Protobuf 在传输前就会拒绝非法 string。
				if err == nil || !strings.Contains(err.Error(), "invalid UTF-8") {
					t.Fatalf("应在传输时拒绝非法字符：%v", err)
				}
				return
			}
			if err != nil || result.GetSpill().GetHash() != fmt.Sprintf("%x", sha256.Sum256([]byte(tc.want))) {
				t.Fatalf("全文未按字节修复 %v，%v", result.GetSpill(), err)
			}
			text := result.GetResult().GetContent()[0].GetText().GetText()
			parts := strings.Split(text, "\n")
			if len(parts) != 3 || !utf8.ValidString(text) || !strings.Contains(text, "\uFFFD") || !strings.HasPrefix(tc.want, parts[0]) || !strings.HasSuffix(tc.want, parts[2]) {
				t.Error("截断结果应是合法的 UTF-8 且保留替代字符")
			}
		})
	}
}
