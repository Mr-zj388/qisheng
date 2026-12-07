package kernel_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var hookService = testv1.ProbeHookService_ServiceDesc.ServiceName

const blockOnFailure = kernelv1.HookFailurePolicy_HOOK_FAILURE_POLICY_BLOCK

func TestHooksRunInOrderAndSeePriorChanges(t *testing.T) {
	var host sdk.Host
	var seen []string
	provider := func(id string, order int32, suffix string) testPlugin {
		return hookProvider(id, &kernelv1.ServiceProvision{ServiceName: hookService, Order: order},
			func(ctx context.Context, req *testv1.EvaluateRequest) (*testv1.EvaluateResponse, error) {
				seen = append(seen, id+":"+req.GetInput()+":"+strings.Join(req.GetAdditionalContext(), ","))
				if sdk.CallerID(ctx) != "owner" || req.GetProbeId() != "probe-1" {
					t.Errorf("调用身份或固定字段错误：%q、%q", sdk.CallerID(ctx), req.GetProbeId())
				}
				return &testv1.EvaluateResponse{
					UpdatedInput: proto.String(req.GetInput() + suffix), AdditionalContext: []string{id},
				}, nil
			})
	}
	startTestPlugins(t, hookOwner(&host), provider("third", 10, "C"),
		provider("second", 10, "B"), provider("zzfirst", -1, "A"))

	initial := &testv1.EvaluateRequest{ProbeId: "probe-1", Input: "起始"}
	result, err := sdk.RunHooks(t.Context(), host, hookService, initial, invokeProbeHook)
	want := []string{"zzfirst:起始:", "second:起始A:zzfirst", "third:起始AB:zzfirst,second"}
	if !slices.Equal(seen, want) {
		t.Fatalf("处理顺序及逐步看到的状态为 %v，期望 %v", seen, want)
	}
	if err != nil || result.BlockReason != "" || result.State.GetInput() != "起始ABC" ||
		!slices.Equal(result.State.GetAdditionalContext(), []string{"zzfirst", "second", "third"}) {
		t.Fatalf("钩子改写和补充上下文应依次叠加，实际为 %+v，错误 %v", result, err)
	}
	if initial.GetInput() != "起始" || len(initial.GetAdditionalContext()) != 0 {
		t.Fatalf("原始输入被修改：%v", initial)
	}
}

func TestHookBlockSurvivesDeadlineAfterRPC(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var host sdk.Host
		blocker := hookProvider("blocker", &kernelv1.ServiceProvision{ServiceName: hookService},
			func(context.Context, *testv1.EvaluateRequest) (*testv1.EvaluateResponse, error) {
				return &testv1.EvaluateResponse{BlockReason: "上下文不足"}, nil
			})
		later := hookProvider("later", &kernelv1.ServiceProvision{ServiceName: hookService, Order: 1},
			func(context.Context, *testv1.EvaluateRequest) (*testv1.EvaluateResponse, error) {
				t.Error("后续处理方收到已被拦下的请求")
				return &testv1.EvaluateResponse{}, nil
			})
		startTestPlugins(t, hookOwner(&host), later, blocker)

		invoke := func(ctx context.Context, conn grpc.ClientConnInterface, req *testv1.EvaluateRequest) (sdk.HookResult[*testv1.EvaluateRequest], error) {
			result, err := invokeProbeHook(ctx, conn, req)
			if err == nil && result.BlockReason != "" {
				// 模拟拥有方已收到拦截，处理响应时跨过处理方的截止时间。
				<-ctx.Done()
			}
			return result, err
		}
		result, err := sdk.RunHooks(t.Context(), host, hookService, &testv1.EvaluateRequest{}, invoke)
		if err != nil || result.BlockReason != "上下文不足" {
			t.Fatalf("应保留期限内收到的拦截原因，实际为 %+v，错误 %v", result, err)
		}
	})
}

func TestHookFailuresFollowPolicyAndTimeout(t *testing.T) {
	for _, tc := range []struct {
		name      string
		policy    kernelv1.HookFailurePolicy
		timeoutMS *int32
		wantCode  codes.Code
		wantTime  time.Duration
	}{
		{name: "默认出错继续", wantCode: codes.Internal},
		{name: "默认超时继续", wantCode: codes.DeadlineExceeded, wantTime: 5 * time.Second},
		{name: "达到最长超时继续", timeoutMS: proto.Int32(60000), wantCode: codes.DeadlineExceeded, wantTime: time.Minute},
		{name: "出错即拦下", policy: blockOnFailure, wantCode: codes.Internal},
		{name: "自定义超时即拦下", policy: blockOnFailure, timeoutMS: proto.Int32(20),
			wantCode: codes.DeadlineExceeded, wantTime: 20 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var host sdk.Host
				var logs bytes.Buffer
				completed := make(chan error, 1)
				failing := hookProvider("failing", &kernelv1.ServiceProvision{
					ServiceName: hookService, TimeoutMs: tc.timeoutMS, FailurePolicy: tc.policy,
				}, func(ctx context.Context, _ *testv1.EvaluateRequest) (*testv1.EvaluateResponse, error) {
					if tc.wantCode == codes.DeadlineExceeded {
						<-ctx.Done()
						completed <- ctx.Err()
						return nil, ctx.Err()
					}
					return nil, status.Error(codes.Internal, "内部细节")
				})
				later := hookProvider("later", &kernelv1.ServiceProvision{ServiceName: hookService, Order: 1},
					func(_ context.Context, req *testv1.EvaluateRequest) (*testv1.EvaluateResponse, error) {
						if tc.policy == blockOnFailure || req.GetInput() != "起始" {
							t.Errorf("后续处理方收到意外的输入：%v", req)
						}
						return &testv1.EvaluateResponse{UpdatedInput: proto.String("继续")}, nil
					})
				logger := slog.New(slog.NewTextHandler(&logs, nil))
				if err := plugintest.Start(t, plugintest.Options{Logger: logger}, hookOwner(&host), failing, later); err != nil {
					t.Fatal(err)
				}

				started := time.Now()
				result, err := sdk.RunHooks(t.Context(), host, hookService, &testv1.EvaluateRequest{Input: "起始"}, invokeProbeHook)
				if elapsed := time.Since(started); err != nil || elapsed != tc.wantTime {
					t.Fatalf("应耗时 %s 并返回策略结果，实际耗时 %s，错误 %v", tc.wantTime, elapsed, err)
				}
				synctest.Wait()
				if tc.wantCode == codes.DeadlineExceeded {
					select {
					case err := <-completed:
						if !errors.Is(err, context.DeadlineExceeded) {
							t.Fatalf("处理方应观察到截止时间到期，实际为 %v", err)
						}
					default:
						t.Fatal("处理方未收到超时取消")
					}
				}
				if tc.policy == blockOnFailure {
					if !strings.Contains(result.BlockReason, "failing") || !strings.Contains(result.BlockReason, tc.wantCode.String()) {
						t.Fatalf("失败拦截应包含处理方和失败状态，实际为 %+v", result)
					}
				} else if result.BlockReason != "" || result.State.GetInput() != "继续" {
					t.Fatalf("默认失败策略应继续执行后续处理方，实际为 %+v", result)
				}
				log := logs.String()
				if !strings.Contains(log, "钩子处理方调用失败") || !strings.Contains(log, "provider_id=failing") ||
					!strings.Contains(log, "grpc_code="+tc.wantCode.String()) || strings.Contains(log, "内部细节") {
					t.Fatalf("调用失败日志应包含处理方和状态：%s", log)
				}
			})
		})
	}
}

func TestHooksRequireDeclaredHookPoint(t *testing.T) {
	var host sdk.Host
	owner := hookOwner(&host)
	owner.dependencies = []string{extensionService}
	startTestPlugins(t, owner)
	initial := &testv1.EvaluateRequest{}
	_, err := sdk.RunHooks(t.Context(), host, hookService, initial, invokeProbeHook)
	assertRPCError(t, err, "SERVICE_DEPENDENCY_UNDECLARED", codes.PermissionDenied, http.StatusForbidden, hookService)
	if _, err := sdk.RunHooks(t.Context(), host, extensionService, initial, invokeProbeHook); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("普通扩展点不能用作钩子，实际为 %v", err)
	}
}

func TestInvalidHookPoliciesPreventStartup(t *testing.T) {
	for _, tc := range []struct {
		name      string
		provision *kernelv1.ServiceProvision
		want      string
	}{
		{name: "负超时", provision: &kernelv1.ServiceProvision{ServiceName: hookService, TimeoutMs: proto.Int32(-1)}, want: "timeout_ms"},
		{name: "零超时", provision: &kernelv1.ServiceProvision{ServiceName: hookService, TimeoutMs: proto.Int32(0)}, want: "timeout_ms"},
		{name: "超出上限", provision: &kernelv1.ServiceProvision{ServiceName: hookService, TimeoutMs: proto.Int32(60001)}, want: "timeout_ms"},
		{name: "未知策略", provision: &kernelv1.ServiceProvision{ServiceName: hookService, FailurePolicy: 99}, want: "无效的钩子失败策略"},
		{name: "普通扩展点策略", provision: &kernelv1.ServiceProvision{ServiceName: extensionService, Order: 1}, want: "只有钩子点"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPlugin{id: "provider", hookProvides: []*kernelv1.ServiceProvision{tc.provision},
				start: func(context.Context, sdk.Host) error {
					t.Error("钩子策略无效时不应启动插件")
					return nil
				}}
			err := plugintest.Start(t, plugintest.Options{}, p)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), tc.provision.GetServiceName()) {
				t.Fatalf("应在启动前报告服务及无效策略 %q，实际为 %v", tc.want, err)
			}
		})
	}
}

type probeHook struct {
	testv1.UnimplementedProbeHookServiceServer
	evaluate func(context.Context, *testv1.EvaluateRequest) (*testv1.EvaluateResponse, error)
}

func (h probeHook) Evaluate(ctx context.Context, req *testv1.EvaluateRequest) (*testv1.EvaluateResponse, error) {
	return h.evaluate(ctx, req)
}

func hookProvider(id string, provision *kernelv1.ServiceProvision,
	evaluate func(context.Context, *testv1.EvaluateRequest) (*testv1.EvaluateResponse, error),
) testPlugin {
	return testPlugin{id: id, hookProvides: []*kernelv1.ServiceProvision{provision},
		start: func(_ context.Context, host sdk.Host) error {
			testv1.RegisterProbeHookServiceServer(host, probeHook{evaluate: evaluate})
			return nil
		}}
}

func hookOwner(dst *sdk.Host) testPlugin {
	return testPlugin{id: "owner", dependencies: []string{hookService},
		start: func(_ context.Context, host sdk.Host) error {
			*dst = host
			return nil
		}}
}

func invokeProbeHook(ctx context.Context, conn grpc.ClientConnInterface, req *testv1.EvaluateRequest) (sdk.HookResult[*testv1.EvaluateRequest], error) {
	response, err := testv1.NewProbeHookServiceClient(conn).Evaluate(ctx, req)
	if err != nil {
		return sdk.HookResult[*testv1.EvaluateRequest]{}, err
	}
	if reason := response.GetBlockReason(); reason != "" {
		return sdk.HookResult[*testv1.EvaluateRequest]{BlockReason: reason}, nil
	}
	next := proto.CloneOf(req)
	if response.UpdatedInput != nil {
		next.Input = response.GetUpdatedInput()
	}
	next.AdditionalContext = append(next.GetAdditionalContext(), response.GetAdditionalContext()...)
	return sdk.HookResult[*testv1.EvaluateRequest]{State: next}, nil
}
