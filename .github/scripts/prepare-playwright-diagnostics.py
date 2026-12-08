import json
import re
import sys
from pathlib import Path
from tempfile import TemporaryDirectory
from urllib.parse import unquote
from zipfile import ZIP_DEFLATED, BadZipFile, ZipFile


MASK = "[REDACTED]"
CREDENTIAL_NAMES = (
    r"authorization|proxy-authorization|cookie|set-cookie|"
    r"(?:x-)?(?:goog-)?api[-_ ]?key|(?:access|refresh|login|session)[-_]?token|token|"
    r"(?:proxy[-_]?)?password|(?:client[-_]?)?secret"
)
CREDENTIAL_NAME = re.compile(rf"(?:{CREDENTIAL_NAMES})", re.IGNORECASE)
HEADER_LINE = re.compile(
    rf"^([ \t]*(?:{CREDENTIAL_NAMES})[ \t]*:[ \t]*)[^\r\n]+", re.IGNORECASE | re.MULTILINE
)
CREDENTIAL_FIELD = re.compile(
    rf'''(?i)(?<![\w-])((?:\\?["'])?(?:{CREDENTIAL_NAMES})(?:\\?["'])?\s*[:=]\s*)'''
    r'''(\[REDACTED\]|\\".*?\\"|"(?:\\.|[^"\\])*"|'[^']*'|[^\s&,;\]}"']+)'''
)
QUERY_VALUE = re.compile(r"([?&#]([^?&#=\s]+)=)[^&#\s\"'<>]*")
# 未标注字段的登录令牌、会话 Cookie 和测试夹具固定值也会出现在动作与快照里。
TEST_CREDENTIAL = re.compile(
    r"(?<![A-Z2-7])[A-Z2-7]{26,}(?![A-Z2-7])"
    r"|(?i:\b(?:Basic|Bearer) [a-z0-9._~+/=-]{4,})"
    r"|gemini-test-key|playwright-(?:model-setting|anthropic-test)-key"
    r"|browser-(?:fake|local-model|new|replaced)-key|(?<=\")pass(?=[\\\"])"
)
CREDENTIAL_INPUT = re.compile(r"api[ _-]?key|password|密码|密钥|令牌", re.IGNORECASE)
TEXT_SUFFIXES = {
    ".txt", ".md", ".log", ".json", ".jsonl", ".ndjson", ".stacks", ".har",
    ".html", ".css", ".js", ".mjs", ".ts", ".tsx", ".xml", ".svg", ".yaml", ".yml",
}
BINARY_SUFFIXES = {
    ".png", ".jpeg", ".jpg", ".webp", ".gif", ".ico", ".avif", ".bmp",
    ".woff", ".woff2", ".ttf", ".otf", ".eot", ".wasm", ".pdf", ".zip",
    ".mp3", ".wav", ".mp4", ".webm", ".ogg", ".opus", ".flac", ".aac", ".mov",
}
BINARY_SIGNATURES = (b"\x89PNG\r\n\x1a\n", b"\xff\xd8\xff", b"RIFF", b"GIF87a", b"GIF89a", b"wOFF", b"wOF2", b"OTTO", b"\x00asm")
SOURCE_SUFFIXES = {".js", ".mjs", ".ts", ".tsx"}


def redact_text(text, *, source=False):
    def redact_query(match):
        name = unquote(match[2])
        return match[1] + MASK if name.lower() == "key" or CREDENTIAL_NAME.fullmatch(name) else match[0]

    def redact_field(match):
        value = match[2]
        for quote in ('\\"', '"', "'"):
            if value.startswith(quote):
                return match[1] + quote + MASK + quote
        return match[0] if source else match[1] + MASK

    text = QUERY_VALUE.sub(redact_query, text)
    if not source:
        text = HEADER_LINE.sub(lambda match: match[1] + MASK, text)
    text = CREDENTIAL_FIELD.sub(redact_field, text)
    return TEST_CREDENTIAL.sub(MASK, text)


def redact_value(value):
    if isinstance(value, str):
        return redact_text(value)
    if isinstance(value, list):
        return [redact_value(item) for item in value]
    if not isinstance(value, dict):
        return value

    name = value.get("name")
    named_credential = isinstance(name, str) and CREDENTIAL_NAME.fullmatch(name)
    params = value.get("params")
    if (value.get("method") in ("fill", "type", "pressSequentially") and isinstance(params, dict)
            and CREDENTIAL_INPUT.search(str(params.get("selector", "")))):
        value = {**value, "params": {key: MASK if key in ("value", "text") else item
                                    for key, item in params.items()}}

    clean = {}
    for key, item in value.items():
        if CREDENTIAL_NAME.fullmatch(key) or (key == "value" and named_credential):
            clean[key] = MASK if item else item
        elif key == "cookies" and isinstance(item, list):
            clean[key] = [redact_value({**cookie, "value": MASK}) for cookie in item]
        else:
            clean[key] = redact_value(item)
    return clean


def json_bytes(value):
    return json.dumps(redact_value(value), ensure_ascii=False, separators=(",", ":")).encode("utf-8")


def is_text_mime(mime):
    mime = mime.split(";", 1)[0].strip().lower()
    return (mime.startswith("text/") or mime.endswith(("+json", "+xml"))
            or mime in {"application/json", "application/javascript", "application/xml",
                        "application/x-www-form-urlencoded", "application/x-ndjson"})


def trace_records(data):
    return [json.loads(line) for line in data.splitlines() if line.strip()]


def text_resources(records):
    for event in records:
        for attachment in event.get("attachments", []):
            if attachment.get("file") and is_text_mime(attachment.get("contentType", "")):
                yield attachment["file"]
        if event.get("type") != "resource-snapshot":
            continue
        snapshot = event["snapshot"]
        for content in (snapshot["request"].get("postData"), snapshot["response"].get("content")):
            if content and content.get("_file") and is_text_mime(content.get("mimeType", "")):
                yield f"resources/{content['_file']}"


def redact_text_file(data):
    text = data.decode("utf-8")
    if text.lstrip().startswith(("{", "[")):
        try:
            return json_bytes(json.loads(text))
        except json.JSONDecodeError:
            pass
    return redact_text(text).encode("utf-8")


def copy_trace(source, target):
    with ZipFile(source) as trace, ZipFile(target, "w", ZIP_DEFLATED) as output:
        records = {name: trace_records(trace.read(name)) for name in trace.namelist()
                   if name.endswith((".trace", ".network"))}
        text_payloads = {name for events in records.values() for name in text_resources(events)}
        for entry in trace.infolist():
            name = entry.filename
            suffix = Path(name).suffix.lower()
            if name in records:
                data = b"".join(json_bytes(record) + b"\n" for record in records[name])
            else:
                data = trace.read(entry)
                if suffix in SOURCE_SUFFIXES and not data.startswith(BINARY_SIGNATURES):
                    data = redact_text(data.decode("utf-8"), source=True).encode("utf-8")
                elif (suffix not in BINARY_SUFFIXES and not data.startswith(BINARY_SIGNATURES)
                        and (suffix in TEXT_SUFFIXES or name in text_payloads)):
                    data = redact_text_file(data)
            output.writestr(name, data)


def failed_workers(suites):
    for suite in suites:
        for spec in suite.get("specs", []):
            for test in spec["tests"]:
                for result in test["results"]:
                    if result["status"] not in ("skipped", test["expectedStatus"]):
                        worker = result["workerIndex"]
                        if isinstance(worker, int) and worker >= 0:
                            yield worker
        yield from failed_workers(suite.get("suites", []))


def warning(source, error):
    print(f"::warning::跳过 {source.name}（{type(error).__name__}）")


def prepare(results, scratch):
    output = scratch / "playwright-diagnostics"
    patterns = ("*/trace.zip", "*/error-context.md", "*/test-failed-*.png",
                "*/attachments/console-access-*.log", "*/attachments/peer-sse-*.jsonl")
    with TemporaryDirectory(dir=scratch) as temporary:
        pending = Path(temporary) / "artifact"
        for pattern in patterns:
            for source in results.glob(pattern):
                try:
                    if source.name == "trace.zip":
                        copy_trace(source, pending)
                    else:
                        data = source.read_bytes()
                        pending.write_bytes(data if source.suffix == ".png" else redact_text_file(data))
                    target = output / source.relative_to(results)
                    target.parent.mkdir(parents=True, exist_ok=True)
                    pending.replace(target)
                except (OSError, BadZipFile, ValueError, TypeError, KeyError, AttributeError) as error:
                    warning(source, error)

        summary = scratch / "playwright-summary.json"
        try:
            workers = set(failed_workers(json.loads(summary.read_bytes())["suites"]))
        except (OSError, ValueError, TypeError, KeyError, AttributeError) as error:
            warning(summary, error)
            return
        for worker in workers:
            log = scratch / f"playwright-netlog-{worker}.json"
            try:
                data = json.loads(log.read_bytes())
                if (not isinstance(data, dict) or not isinstance(data.get("constants"), dict)
                        or not isinstance(data.get("events"), list) or not data["events"]):
                    raise ValueError("无效的 Chromium NetLog 结构")
                pending.write_bytes(json_bytes(data))
                output.mkdir(parents=True, exist_ok=True)
                pending.replace(output / log.name)
            except (OSError, ValueError) as error:
                warning(log, error)


if __name__ == "__main__":
    prepare(Path(sys.argv[1]), Path(sys.argv[2]))
