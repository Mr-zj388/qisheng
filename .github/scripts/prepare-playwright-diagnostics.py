import json
import re
import shutil
import sys
from pathlib import Path
from zipfile import ZIP_DEFLATED, BadZipFile, ZipFile


# 登录令牌和会话 Cookie 使用 Go 的 rand.Text，可能出现在 URL、正文和快照中。
# 模型密钥与代理密码来自仓库内固定的测试夹具。
TEST_CREDENTIAL = re.compile(
    rb"(?<![A-Z2-7])[A-Z2-7]{26,}(?![A-Z2-7])"
    rb"|(?i:\b(?:Basic|Bearer) [a-z0-9._~+/=-]{4,})"
    rb'|browser-fake-key|(?<=")pass(?=[\\"])'
)


def redact(data):
    return TEST_CREDENTIAL.sub(b"[REDACTED]", data)


def copy_trace(source, target):
    try:
        with ZipFile(source) as trace, ZipFile(target, "w", ZIP_DEFLATED) as output:
            for entry in trace.infolist():
                output.writestr(entry.filename, redact(trace.read(entry)))
    except BadZipFile:
        target.unlink(missing_ok=True)
        print("跳过未完整写入的 Playwright trace")


def failed_workers(suites):
    for suite in suites:
        for spec in suite.get("specs", []):
            for test in spec["tests"]:
                for result in test["results"]:
                    if result["status"] not in ("skipped", test["expectedStatus"]):
                        yield result["workerIndex"]
        yield from failed_workers(suite.get("suites", []))


def prepare(results, scratch):
    output = scratch / "playwright-diagnostics"
    for pattern in ("*/trace.zip", "*/error-context.md", "*/test-failed-*.png"):
        for source in results.glob(pattern):
            target = output / source.relative_to(results)
            target.parent.mkdir(parents=True, exist_ok=True)
            if source.name == "trace.zip":
                copy_trace(source, target)
            elif source.suffix == ".md":
                target.write_bytes(redact(source.read_bytes()))
            else:
                shutil.copyfile(source, target)

    summary = scratch / "playwright-summary.json"
    if summary.is_file():
        report = json.loads(summary.read_bytes())
        for worker in set(failed_workers(report["suites"])):
            log = scratch / f"playwright-netlog-{worker}.json"
            if log.is_file():
                output.mkdir(parents=True, exist_ok=True)
                (output / log.name).write_bytes(redact(log.read_bytes()))


if __name__ == "__main__":
    prepare(Path(sys.argv[1]), Path(sys.argv[2]))
