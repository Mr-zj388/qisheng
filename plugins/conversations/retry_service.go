package conversations

import (
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"time"

	agentsv1 "github.com/Mr-zj388/qisheng/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
)

const (
	defaultRetriesBeforeOutput = 4
	defaultRetriesAfterOutput  = 5
	initialRetryDelayMS        = 500
	retryJitter                = 0.1
)

func (s *service) runWithRetries(ctx context.Context, current *session, run *activeRun,
	request *agentsv1.AdvanceRunRequest, policy *modelsv1.RetryPolicy) error {
	for attempt := int32(1); ctx.Err() == nil; attempt++ {
		// 已经持久化的条目构成本次尝试的上下文，包括本轮的提问。
		request.Items = nil
		var output runOutput
		current.mu.Lock()
		run.output = &output
		if prompt := current.selectedBranch().systemPrompt; request.GetAgent().GetId() != "" && prompt != nil {
			// 每次尝试都使用会话日志推导出的提示词。设置修改在下一次运行生效。
			request.Agent.SystemPrompt = *prompt
		}
		err := s.readBranch(ctx, current, func(record *conversationsv1.ConversationEvent) {
			request.Items = appendContext(request.Items, record)
		})
		current.mu.Unlock()
		if err != nil {
			return s.finishRun(ctx, current, run, nil, nil, err)
		}

		result, err := s.advanceAttempt(ctx, current, run, request, &output)
		if err != nil {
			return err
		}
		retry := planRetry(result.finished.GetError(), policy, attempt, rand.Float64())
		if retry == nil {
			return s.finishRun(ctx, current, run, output.snapshots(), result.finished, result.cause)
		}
		scheduled, err := s.scheduleRetry(ctx, current, run, retry)
		if err != nil {
			return err
		}
		if !scheduled {
			return s.finishRun(ctx, current, run, output.snapshots(), result.finished, result.cause)
		}
		timer := time.NewTimer(time.Duration(retry.GetDelayMs()) * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
		}
	}
	return s.finishRun(ctx, current, run, nil, nil, ctx.Err())
}

func planRetry(failure *commonv1.RunError, policy *modelsv1.RetryPolicy, attempt int32, random float64) *commonv1.RetryScheduled {
	if !failure.GetRetryable() {
		return nil
	}
	switch commonv1.ModelErrorCode(commonv1.ModelErrorCode_value[failure.GetCode()]) {
	case commonv1.ModelErrorCode_MODEL_RATE_LIMITED, commonv1.ModelErrorCode_MODEL_SERVER_ERROR,
		commonv1.ModelErrorCode_MODEL_TIMEOUT, commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR:
	default:
		return nil
	}
	limit := int32(defaultRetriesBeforeOutput)
	if failure.GetHasOutput() {
		limit = defaultRetriesAfterOutput
		if policy != nil && policy.MaxAttemptsAfterOutput != nil {
			limit = policy.GetMaxAttemptsAfterOutput()
		}
	} else if policy != nil && policy.MaxAttemptsBeforeOutput != nil {
		limit = policy.GetMaxAttemptsBeforeOutput()
	}
	if attempt > limit {
		return nil
	}
	// 沿用 DSH 的 500 毫秒起步和 ±10% 抖动。最多五次，退避不会超过其 10 秒本地上限。
	exponential := initialRetryDelayMS << (attempt - 1)
	localDelay := int64(math.Round(float64(exponential) * (1 - retryJitter + 2*retryJitter*random)))
	delay := min(max(localDelay, failure.GetRetryAfterMs()), math.MaxInt64/int64(time.Millisecond))
	return &commonv1.RetryScheduled{Attempt: attempt, MaxAttempts: limit, DelayMs: delay, Error: failure}
}

func (s *service) scheduleRetry(ctx context.Context, current *session, run *activeRun,
	retry *commonv1.RetryScheduled) (bool, error) {
	current.mu.Lock()
	defer current.mu.Unlock()
	if ctx.Err() != nil {
		return false, nil
	}
	for _, item := range slices.Clone(run.output.items) {
		event := &commonv1.RunEvent{RunId: run.id, Event: &commonv1.RunEvent_ItemInvalidated{
			ItemInvalidated: &commonv1.ItemInvalidated{ItemId: item.item.GetId()},
		}}
		// 恢复时跳过已经作废的检查点条目，即使进程在等待期间退出。
		if err := s.append(current, runRecord("item_invalidated", event), false); err != nil {
			return false, err
		}
	}
	event := &commonv1.RunEvent{RunId: run.id, Event: &commonv1.RunEvent_RetryScheduled{RetryScheduled: retry}}
	if err := s.append(current, runRecord("retry_scheduled", event), false); err != nil {
		return false, err
	}
	run.retry = retry
	return true, nil
}
