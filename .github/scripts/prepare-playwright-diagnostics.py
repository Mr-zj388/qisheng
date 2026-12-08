import json
import re
import sys
import zlib
from pathlib import Path, PurePosixPath
from tempfile import TemporaryDirectory
from urllib.parse import unquote_plus
from zipfile import ZIP_DEFLATED, BadZipFile, ZipFile


MASK = "[REDACTED]"
CREDENTIAL_NAMES = (
    r"authorization|proxy-authorization|cookie|set-cookie|"
    r"(?:x-)?(?:goog-)?api[-_ ]?key|(?:x-)?(?:auth|access|refresh|login|session)[-_]?token|token|"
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
FORM_VALUE = re.compile(r"((?:^|&)([^&=\s]+)=)[^&]*")
FORM_MIME = "application/x-www-form-urlencoded"
# 未标注字段的登录令牌、会话 Cookie 和测试夹具固定值也会出现在动作与快照里。
TEST_CREDENTIAL = re.compile(
    r"(?<![A-Z2-7])[A-Z2-7]{26,}(?![A-Z2-7])"
    r"|(?i:\b(?:Basic|Bearer) [a-z0-9._~+/=-]{4,})"
    r"|gemini-test-key|playwright-(?:model-setting|anthropic-test)-key"
    r"|browser-(?:fake|local-model|new|replaced)-key|(?<=\")pass(?=[\\\"])"
)
CREDENTIAL_INPUT = re.compile(r"\b(?:api[ _-]?key|token|password|secret)\b|密码|密钥|令牌", re.IGNORECASE)
FILL_TITLE = re.compile(r"\bfill\b", re.IGNORECASE)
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


def is_credential_parameter(name):
    name = unquote_plus(name)
    return name.lower() == "key" or CREDENTIAL_NAME.fullmatch(name)


def redact_text(text, *, source=False, form=False):
    def redact_query(match):
        return match[1] + MASK if is_credential_parameter(match[2]) else match[0]

    def redact_field(match):
        value = match[2]
        for quote in ('\\"', '"', "'"):
            if value.startswith(quote):
                return match[1] + quote + MASK + quote
        return match[0] if source else match[1] + MASK

    text = (FORM_VALUE if form else QUERY_VALUE).sub(redact_query, text)
    if not source:
        text = HEADER_LINE.sub(lambda match: match[1] + MASK, text)
    text = CREDENTIAL_FIELD.sub(redact_field, text)
    return TEST_CREDENTIAL.sub(MASK, text)


def redact_input(action, params):
    title = action.get("title", "")
    method = action.get("method")
    test_fill = (action.get("class") == "Test" and method == "pw:api"
                 and isinstance(title, str) and FILL_TITLE.search(title))
    if not test_fill and method not in ("fill", "type", "pressSequentially"):
        return action

    target = " ".join(str(params.get(key, "")) for key in ("selector", "locator"))
    if test_fill:
        # 标题里也可能描述目标，先去掉填入的文本，避免把普通输入内容误认成字段名。
        entered = params.get("value") or params.get("text")
        title_target = title.replace(entered, "") if isinstance(entered, str) and entered else title
        target = f"{target} {action.get('subtitle', '')} {title_target}"
    if not CREDENTIAL_INPUT.search(target):
        return action

    redacted = {**action, "params": {key: MASK if key in ("value", "text") else item
                                     for key, item in params.items()}}
    if test_fill:
        redacted["title"] = f'Fill "{MASK}"'
    return redacted


def redact_value(value, *, request_parameter=False, form_parameters=False):
    if isinstance(value, str):
        return redact_text(value)
    if isinstance(value, list):
        return [redact_value(item) for item in value]
    if not isinstance(value, dict):
        return value

    name = value.get("name")
    named_credential = isinstance(name, str) and (
        is_credential_parameter(name) if request_parameter else CREDENTIAL_NAME.fullmatch(name)
    )
    params = value.get("params")
    if isinstance(params, dict):
        value = redact_input(value, params)

    clean = {}
    for key, item in value.items():
        if CREDENTIAL_NAME.fullmatch(key) or (key == "value" and named_credential):
            clean[key] = MASK if item else item
        elif isinstance(item, list) and (key == "queryString" or (key == "params" and form_parameters)):
            clean[key] = [redact_value(parameter, request_parameter=True) for parameter in item]
        elif key == "postData" and isinstance(item, dict):
            mime = item.get("mimeType")
            clean[key] = redact_value(item, form_parameters=isinstance(mime, str) and media_type(mime) == FORM_MIME)
        elif key == "cookies" and isinstance(item, list):
            clean[key] = [redact_value({**cookie, "value": MASK}) for cookie in item]
        else:
            clean[key] = redact_value(item)
    return clean


def json_bytes(value):
    return json.dumps(redact_value(value), ensure_ascii=False, separators=(",", ":")).encode("utf-8")


def media_type(mime):
    return mime.split(";", 1)[0].strip().lower()


def is_text_mime(mime):
    return (mime.startswith("text/") or mime.endswith(("+json", "+xml"))
            or mime in {"application/json", "application/javascript", "application/xml",
                        FORM_MIME, "application/x-ndjson"})


def trace_records(data):
    return [json.loads(line) for line in data.splitlines() if line.strip()]


def archive_path(name):
    path = PurePosixPath(name.replace("\\", "/"))
    if not path.parts or path.is_absolute() or any(part == ".." or ":" in part for part in path.parts):
        raise ValueError("无效的 trace 归档路径")
    return path


def text_resources(records):
    for event in records:
        for attachment in event.get("attachments", []):
            mime = media_type(attachment.get("contentType", ""))
            if attachment.get("file") and is_text_mime(mime):
                yield archive_path(attachment["file"]), mime
        if event.get("type") != "resource-snapshot":
            continue
        snapshot = event["snapshot"]
        for content in (snapshot["request"].get("postData"), snapshot["response"].get("content")):
            if not content or not content.get("_file"):
                continue
            path = archive_path(content["_file"])
            mime = media_type(content.get("mimeType", ""))
            if is_text_mime(mime):
                if path.parts[0] != "resources":
                    path = PurePosixPath("resources") / path
                yield path, mime


def redact_text_file(data, *, form=False):
    text = data.decode("utf-8")
    if text.lstrip().startswith(("{", "[")):
        try:
            return json_bytes(json.loads(text))
        except json.JSONDecodeError:
            pass
    return redact_text(text, form=form).encode("utf-8")


def copy_trace(source, target):
    with ZipFile(source) as trace, ZipFile(target, "w", ZIP_DEFLATED) as output:
        records = {name: trace_records(trace.read(name)) for name in trace.namelist()
                   if name.endswith((".trace", ".network"))}
        text_payloads = {path: mime for events in records.values() for path, mime in text_resources(events)}
        for entry in trace.infolist():
            name = entry.filename
            path = archive_path(name)
            suffix = path.suffix.lower()
            if name in records:
                data = b"".join(json_bytes(record) + b"\n" for record in records[name])
            else:
                data = trace.read(entry)
                if suffix in SOURCE_SUFFIXES and not data.startswith(BINARY_SIGNATURES):
                    data = redact_text(data.decode("utf-8"), source=True).encode("utf-8")
                elif (suffix not in BINARY_SUFFIXES and not data.startswith(BINARY_SIGNATURES)
                        and (suffix in TEXT_SUFFIXES or path in text_payloads)):
                    data = redact_text_file(data, form=text_payloads.get(path) == FORM_MIME)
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
    kind = "zlib.error" if isinstance(error, zlib.error) else type(error).__name__
    print(f"::warning::跳过 {source.name}（{kind}）")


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
                except (OSError, BadZipFile, zlib.error, EOFError, RuntimeError,
                        ValueError, TypeError, KeyError, AttributeError) as error:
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
