import json
import runpy
import struct
import subprocess
import tempfile
import unittest
import zlib
from contextlib import redirect_stdout
from io import StringIO
from pathlib import Path
from unittest.mock import patch
from zipfile import ZipFile

prepare = runpy.run_path(str(Path(__file__).with_name("prepare-playwright-diagnostics.py")))["prepare"]


def png_chunk(name, data):
    return struct.pack(">I", len(data)) + name + data + struct.pack(">I", zlib.crc32(name + data))


class DiagnosticsTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.scratch = Path(temp.name)
        self.results = self.scratch / "test-results"
        self.case = self.results / "failed-case"
        self.case.mkdir(parents=True)
        self.output = self.scratch / "playwright-diagnostics"

    def summary(self, results):
        (self.scratch / "playwright-summary.json").write_text(json.dumps({
            "suites": [{"suites": [{"specs": [{"tests": [{
                "expectedStatus": "passed",
                "results": [{"status": status, "workerIndex": index}
                            for index, status in enumerate(results)],
            }]}]}]}],
        }), encoding="utf-8")

    def test_redacts_trace_and_preserves_binary_and_trace_loader(self):
        self.summary(["timedOut"])
        keys = ["gemini-test-key", "playwright-model-setting-key", "browser-local-model-key",
                "playwright-anthropic-test-key", "browser-new-key", "browser-replaced-key"]
        secrets = keys + ["header-value", "another-header", "auth-value", "session-value",
                          "query/key", "query-token", "body-secret", "fixture-password", "custom-fill"]
        png = b"\x89PNG\r\n\x1a\n" + b"".join((
            png_chunk(b"IHDR", struct.pack(">IIBBBBB", 1, 1, 8, 0, 0, 0, 0)),
            png_chunk(b"tEXt", b"Fixture\x00gemini-test-key"),
            png_chunk(b"IDAT", zlib.compress(b"\x00\x00")),
            png_chunk(b"IEND", b""),
        ))
        trace = [
            {"type": "context-options", "version": 8, "origin": "library", "browserName": "chromium",
             "options": {}, "wallTime": 1000, "monotonicTime": 0},
            {"type": "before", "callId": "call@1", "startTime": 1, "class": "Frame", "method": "fill",
             "params": {"selector": 'internal:label="API Key"s', "value": "custom-fill"}},
            {"type": "after", "callId": "call@1", "endTime": 4, "attachments": [
                {"name": "access", "file": "attachments/access", "contentType": "text/plain"},
            ]},
            {"type": "console", "messageType": "log", "text": " ".join(keys)},
        ]
        network = {"type": "resource-snapshot", "snapshot": {
            "request": {"method": "PATCH", "url": "http://localhost/model?key=query%2Fkey&token=query-token&view=1",
                        "headers": [{"name": "x-goog-api-key", "value": "header-value"},
                                    {"name": "api-key", "value": "another-header"},
                                    {"name": "Authorization", "value": "auth-value"}],
                        "postData": {"mimeType": "application/json", "_file": "body",
                                     "text": '{"apiKey":"fixture-password"}'}},
            "response": {"status": 200, "headers": [{"name": "Set-Cookie", "value": "session=session-value"},
                                                    {"name": "X-Request-Id", "value": "request-1"}],
                         "content": {"mimeType": "text/plain", "_file": "message"}},
            "timings": {"wait": 17},
        }}
        with ZipFile(self.case / "trace.zip", "w") as archive:
            archive.writestr("0-trace.trace", "\n".join(map(json.dumps, trace)))
            archive.writestr("0-trace.network", json.dumps(network))
            archive.writestr("resources/body", json.dumps({"apiKey": keys[0], "api_key": keys[1],
                                                          "token": "body-secret", "password": "fixture-password"}))
            archive.writestr("resources/message", "x-api-key: header-value\napiKey=browser-local-model-key")
            archive.writestr("attachments/access", 'request_id=request-1 secret="body-secret"')
            archive.writestr("src/test.ts", 'const token = await login();\nconst password = "fixture-password";')
            archive.writestr("resources/frame.png", png)
            archive.writestr("resources/mislabeled.txt", png)
            archive.writestr("resources/font.woff2", b"wOF2\x00" + keys[0].encode())
        (self.case / "error-context.md").write_text("token=query-token\n" + " ".join(keys), encoding="utf-8")
        attachments = self.case / "attachments"
        attachments.mkdir()
        (attachments / "console-access-0.log").write_text(
            'request_id=request-1 duration=17ms password="fixture-password"', encoding="utf-8")
        (attachments / "peer-sse-0.jsonl").write_text(
            '{"event":"conversation_list_changed","timestamp":123}', encoding="utf-8")
        (self.scratch / "playwright-netlog-0.json").write_text(json.dumps({
            "constants": {}, "events": [{"params": {"headers": ["x-api-key: header-value"]}}],
        }), encoding="utf-8")

        prepare(self.results, self.scratch)

        staged = self.output / self.case.name
        unpacked = self.scratch / "unpacked"
        with ZipFile(staged / "trace.zip") as archive:
            self.assertIsNone(archive.testzip())
            self.assertEqual(archive.read("resources/frame.png"), png)
            self.assertEqual(archive.read("resources/mislabeled.txt"), png)
            self.assertEqual(archive.read("resources/font.woff2"), b"wOF2\x00" + keys[0].encode())
            self.assertEqual(archive.read("src/test.ts"),
                             b'const token = await login();\nconst password = "[REDACTED]";')
            for name in ("0-trace.trace", "0-trace.network", "resources/body", "resources/message",
                         "attachments/access"):
                for secret in secrets:
                    self.assertNotIn(secret.encode(), archive.read(name), name)
            self.assertNotIn(b"query%2Fkey", archive.read("0-trace.network"))
            post = json.loads(archive.read("0-trace.network"))["snapshot"]["request"]["postData"]
            self.assertEqual(json.loads(post["text"]), {"apiKey": "[REDACTED]"})
            archive.extractall(unpacked)
        netlog = json.loads((self.output / "playwright-netlog-0.json").read_bytes())
        self.assertNotIn("header-value", json.dumps(netlog))
        self.assertNotIn("query-token", (staged / "error-context.md").read_text(encoding="utf-8"))
        log = (staged / "attachments/console-access-0.log").read_text(encoding="utf-8")
        self.assertIn("request_id=request-1 duration=17ms", log)
        self.assertNotIn("fixture-password", log)
        self.assertEqual((staged / "attachments/peer-sse-0.jsonl").read_bytes(),
                         (attachments / "peer-sse-0.jsonl").read_bytes())
        subprocess.run(["node", "-e", """
const { createRequire } = require('node:module');
const { join, dirname } = require('node:path');
const test = createRequire(require.resolve('@playwright/test'));
const playwright = createRequire(test.resolve('playwright'));
const { iso: { TraceLoader }, tools: { DirTraceLoaderBackend } } = require(
  join(dirname(playwright.resolve('playwright-core/package.json')), 'lib/coreBundle.js'));
(async () => {
  const loader = new TraceLoader();
  await loader.load(new DirTraceLoaderBackend(process.argv[1]));
  const [context] = loader.contextEntries;
  if (context.actions[0]?.method !== 'fill' || context.resources[0]?.timings.wait !== 17)
    throw new Error('TraceLoader could not recover the action or timing');
})().catch(error => { console.error(error); process.exitCode = 1; });
""", str(unpacked)], check=True)

    def test_missing_or_invalid_summary_preserves_available_files(self):
        (self.case / "error-context.md").write_text("an assertion failed", encoding="utf-8")
        (self.case / "test-failed-1.png").write_bytes(b"screenshot")
        (self.case / "trace.zip").write_bytes(b"truncated zip")
        valid = self.results / "valid-case"
        valid.mkdir()
        with ZipFile(valid / "trace.zip", "w") as trace:
            trace.writestr("test.trace", '{"type":"console","text":"token=private"}')
        for summary in (None, b'{"suites": [', b'{"suites": null}'):
            if summary is not None:
                (self.scratch / "playwright-summary.json").write_bytes(summary)
            warnings = StringIO()
            with redirect_stdout(warnings):
                prepare(self.results, self.scratch)
            self.assertIn("playwright-summary.json", warnings.getvalue())
            self.assertIn("trace.zip", warnings.getvalue())
            self.assertFalse((self.output / "failed-case/trace.zip").exists())
            self.assertTrue((self.output / "failed-case/error-context.md").is_file())
            self.assertTrue((self.output / "failed-case/test-failed-1.png").is_file())
            with ZipFile(self.output / "valid-case/trace.zip") as trace:
                self.assertNotIn(b"private", trace.read("test.trace"))

    def test_bad_or_unreadable_netlog_does_not_discard_other_outputs(self):
        self.summary(["timedOut", "failed", "failed", "failed", "passed", "failed"])
        (self.case / "error-context.md").write_text("timeout", encoding="utf-8")
        (self.case / "test-failed-1.png").write_bytes(b"locked screenshot")
        valid = b'{"constants": {}, "events": [{"type": 5}]}'
        for worker, data in enumerate((valid, b'', b'{"events": [', valid, valid, b'{"events": {}}')):
            (self.scratch / f"playwright-netlog-{worker}.json").write_bytes(data)
        read_bytes = Path.read_bytes

        def read(path):
            if path.name in ("playwright-netlog-3.json", "test-failed-1.png"):
                raise PermissionError("locked")
            return read_bytes(path)

        warnings = StringIO()
        with patch.object(Path, "read_bytes", read), redirect_stdout(warnings):
            prepare(self.results, self.scratch)
        self.assertTrue((self.output / "failed-case/error-context.md").is_file())
        self.assertEqual([p.name for p in self.output.glob("playwright-netlog-*.json")],
                         ["playwright-netlog-0.json"])
        for name in ("playwright-netlog-1.json", "playwright-netlog-2.json", "playwright-netlog-3.json", "playwright-netlog-5.json",
                     "test-failed-1.png"):
            self.assertIn(name, warnings.getvalue())
