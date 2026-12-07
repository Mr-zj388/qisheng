import { ApiError } from "@qisheng/ui-sdk";

export const startupRetryIntervalMs = 250;
export const maxStartupRetries = 40;

export function isServiceUnavailable(error: unknown) {
  return (
    error instanceof ApiError &&
    error.status === 503 &&
    error.errorCode === "SERVICE_UNAVAILABLE"
  );
}

export const conversationReadRetries = {
  retry: (count: number, error: Error) =>
    count < (isServiceUnavailable(error) ? maxStartupRetries : 3),
  retryDelay: (attempt: number, error: Error) =>
    isServiceUnavailable(error)
      ? startupRetryIntervalMs
      : Math.min(1000 * 2 ** attempt, 30_000),
};
