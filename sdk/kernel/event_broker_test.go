package kernel_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const probeTopic = "publisher.probe.updated"

func TestEventBroadcastKeepsNewestForSlowSubscriber(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var publisher sdk.Host
		var fast, slow sdk.EventSubscription
		startTestPlugins(t, eventPublisher(&publisher), eventSubscriber("fast", &fast), eventSubscriber("slow", &slow))

		const total, capacity = 70, 64
		for i := int32(1); i <= total; i++ {
			event := &testv1.ProbeUpdated{Sequence: i}
			if err := publisher.Publish(probeTopic, event); err != nil {
				t.Fatal(err)
			}
			event.Sequence = -1
			recvProbeUpdated(t, t.Context(), fast, i).Sequence = -2
		}
		if fast.Dropped() != 0 || slow.Dropped() != total-capacity {
			t.Fatalf("快订阅和慢订阅丢弃数分别为 %d、%d", fast.Dropped(), slow.Dropped())
		}
		for i := int32(total - capacity + 1); i <= total; i++ {
			recvProbeUpdated(t, t.Context(), slow, i)
		}
	})
}

func TestEventRequiresMatchingManifestDeclaration(t *testing.T) {
	var publisher, subscriber sdk.Host
	startTestPlugins(t, eventPublisher(&publisher), testPlugin{
		id: "subscriber", subscribes: []string{probeTopic},
		start: func(_ context.Context, host sdk.Host) error {
			subscriber = host
			return nil
		},
	})
	assertRPCError(t, subscriber.Publish(probeTopic, &testv1.ProbeUpdated{}),
		"EVENT_TOPIC_UNDECLARED", codes.PermissionDenied, http.StatusForbidden, "未声明发布")
	_, err := publisher.Subscribe(probeTopic)
	assertRPCError(t, err, "EVENT_TOPIC_UNDECLARED", codes.PermissionDenied, http.StatusForbidden, "未声明订阅")

	if err := publisher.Publish(probeTopic, (*testv1.ProbeUpdated)(nil)); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("空消息应返回 InvalidArgument，实际为 %v", err)
	}
}

func TestInvalidEventDeclarationsPreventStartup(t *testing.T) {
	for _, tc := range []struct {
		name       string
		publishes  []string
		subscribes []string
		want       string
	}{
		{name: "主题结构", subscribes: []string{"publisher.updated"}, want: "必须使用 <插件>.<实体>.<动作过去式>"},
		{name: "发布方前缀", publishes: []string{"other.probe.updated"}, want: "本插件 ID 前缀"},
		{name: "重复发布声明", publishes: []string{probeTopic, probeTopic}, want: "重复声明事件主题"},
		{name: "重复订阅声明", subscribes: []string{probeTopic, probeTopic}, want: "重复声明事件主题"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPlugin{id: "publisher", publishes: tc.publishes, subscribes: tc.subscribes,
				start: func(context.Context, sdk.Host) error {
					t.Error("清单无效时不应启动插件")
					return nil
				}}
			err := plugintest.Start(t, plugintest.Options{}, p)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("清单应因 %q 被拒绝，实际为 %v", tc.want, err)
			}
		})
	}
}

func TestEventSubscriptionsEndWhenPluginRestarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var publisher sdk.Host
		var oldHost sdk.Host
		var queued sdk.EventSubscription
		var client kernelv1.PluginServiceClient
		fail := make(chan struct{}, 1)
		startRecv := make(chan struct{})
		fresh := make(chan sdk.EventSubscription, 1)
		received := make(chan error, 1)
		provider := probeProvider()
		provider.start = func(_ context.Context, host sdk.Host) error {
			testv1.RegisterProbeServiceServer(host, probe{})
			host.Go(func(ctx context.Context) error {
				select {
				case <-fail:
					return errors.New("测试依赖失败")
				case <-ctx.Done():
					return nil
				}
			})
			return nil
		}
		p := testPlugin{id: "subscriber", subscribes: []string{probeTopic}, dependencies: []string{probeService},
			start: func(_ context.Context, host sdk.Host) error {
				sub, err := host.Subscribe(probeTopic)
				if err != nil {
					return err
				}
				if oldHost != nil {
					fresh <- sub
					return nil
				}
				oldHost, queued = host, sub
				host.Go(func(ctx context.Context) error {
					select {
					case <-startRecv:
					case <-ctx.Done():
						return nil
					}
					waiting, err := host.Subscribe(probeTopic)
					if err != nil {
						return err
					}
					_, err = waiting.Recv(ctx)
					received <- err
					if errors.Is(err, io.EOF) {
						return nil
					}
					return err
				})
				return nil
			}}
		startTestPlugins(t, eventPublisher(&publisher), provider, p, pluginObserver(&client))
		if err := publisher.Publish(probeTopic, &testv1.ProbeUpdated{Sequence: 1}); err != nil {
			t.Fatal(err)
		}
		close(startRecv)
		synctest.Wait()
		select {
		case err := <-received:
			t.Fatalf("新订阅不应收到此前的事件，实际提前结束：%v", err)
		default:
		}
		fail <- struct{}{}
		synctest.Wait()
		select {
		case err := <-received:
			if !errors.Is(err, io.EOF) {
				t.Fatalf("应唤醒阻塞的读取并返回 EOF，实际为 %v", err)
			}
		default:
			t.Fatal("订阅卸载后仍在等待事件")
		}
		if _, err := queued.Recv(t.Context()); !errors.Is(err, io.EOF) {
			t.Fatalf("卸载应丢弃积压事件并返回 EOF，实际为 %v", err)
		}
		if _, err := oldHost.Subscribe(probeTopic); status.Code(err) != codes.Canceled {
			t.Fatalf("旧宿主不能创建订阅，实际为 %v", err)
		}

		time.Sleep(time.Second)
		synctest.Wait()
		history := assertPluginState(t, supervisionList(t, client), "subscriber", running).GetStateChanges()
		assertHistory(t, history, waiting, loading, running, unloading, waiting, loading, running)
		select {
		case sub := <-fresh:
			if err := publisher.Publish(probeTopic, &testv1.ProbeUpdated{Sequence: 2}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			recvProbeUpdated(t, ctx, sub, 2)
			sub.Close()
			sub.Close()
			if _, err := sub.Recv(ctx); !errors.Is(err, io.EOF) {
				t.Fatalf("主动关闭应返回 EOF，实际为 %v", err)
			}
		default:
			t.Fatal("重启的插件应得到新订阅")
		}
	})
}

func eventPublisher(dst *sdk.Host) testPlugin {
	return testPlugin{id: "publisher", publishes: []string{probeTopic},
		start: func(_ context.Context, host sdk.Host) error {
			*dst = host
			return nil
		}}
}

func eventSubscriber(id string, dst *sdk.EventSubscription) testPlugin {
	return testPlugin{id: id, subscribes: []string{probeTopic},
		start: func(_ context.Context, host sdk.Host) error {
			sub, err := host.Subscribe(probeTopic)
			*dst = sub
			return err
		}}
}

func recvProbeUpdated(t *testing.T, ctx context.Context, sub sdk.EventSubscription, sequence int32) *testv1.ProbeUpdated {
	t.Helper()
	message, err := sub.Recv(ctx)
	event, ok := message.(*testv1.ProbeUpdated)
	if err != nil || !ok || event.GetSequence() != sequence {
		t.Fatalf("应收到序号 %d 的 ProbeUpdated，实际为 %v，错误 %v", sequence, message, err)
	}
	return event
}
