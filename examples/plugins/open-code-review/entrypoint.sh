#!/usr/bin/env bash
set -euo pipefail

HTTP_MODE=0
MODE_EXPLICIT=0
LISTEN_ADDR=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    ./entrypoint.sh|/app/entrypoint.sh|entrypoint.sh)
      shift
      ;;
    --http)
      HTTP_MODE=1
      MODE_EXPLICIT=1
      shift
      ;;
    --listen)
      if [[ $# -lt 2 ]]; then
        echo "missing value for --listen" >&2
        exit 2
      fi
      HTTP_MODE=1
      MODE_EXPLICIT=1
      LISTEN_ADDR="$2"
      shift 2
      ;;
    --stdio)
      HTTP_MODE=0
      MODE_EXPLICIT=1
      shift
      ;;
    *)
      echo "unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

if [[ -n "${PORT:-}" && "${MODE_EXPLICIT}" -eq 0 ]]; then
  HTTP_MODE=1
fi
if [[ -z "${LISTEN_ADDR}" ]]; then
  LISTEN_ADDR="0.0.0.0:${PORT:-8080}"
fi

export OCR_HTTP_MODE="${HTTP_MODE}"
export OCR_LISTEN_ADDR="${LISTEN_ADDR}"

IFS= read -r -d '' OCR_SERVER_PY <<'PY' || true
import json
import os
import re
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

JSONRPC_VERSION = "2.0"
ERR_PARSE_ERROR = -32700
ERR_INVALID_REQUEST = -32600
ERR_METHOD_NOT_FOUND = -32601
ERR_INVALID_PARAMS = -32602
ERR_INTERNAL_ERROR = -32603

START_MARKER = "<<<FACTORY_JSON>>>"
END_MARKER = "<<<END_FACTORY_JSON>>>"

MANIFEST = {
    "name": "open-code-review",
    "version": "1.0.0",
    "api": "^1",
    "provides": [
        {"kind": "agent", "role": "reviewer"},
    ],
    "runtime": {
        "type": "container",
        "image": "ghcr.io/agency/factory-plugin-open-code-review:1.0.0",
        "protocol": "jsonrpc-stdio",
        "command": ["./entrypoint.sh"],
    },
    "permissions": {
        "network": ["api.github.com"],
        "secrets": ["REVIEW_API_KEY"],
        "filesystem": "run-workspace-ro",
    },
    "hooks": [],
}


def log(msg: str) -> None:
    sys.stderr.write(f"[open-code-review] {msg}\n")
    sys.stderr.flush()


def strip_single_fence(text: str) -> str:
    s = text.strip()
    if not s.startswith("```"):
        return s
    nl = s.find("\n")
    if nl < 0:
        return s
    rest = s[nl + 1 :]
    end = rest.rfind("```")
    if end < 0:
        return s
    return rest[:end].strip()


def extract_factory_json(raw: str) -> dict:
    trimmed = raw.strip()
    if not trimmed:
        raise ValueError("agent output is empty")

    search = trimmed
    found_pair = False
    last_err = None
    while True:
        end_idx = search.rfind(END_MARKER)
        if end_idx < 0:
            break
        start_idx = search.rfind(START_MARKER, 0, end_idx)
        if start_idx < 0:
            break
        found_pair = True
        block = strip_single_fence(search[start_idx + len(START_MARKER) : end_idx])
        try:
            data = json.loads(block)
            if isinstance(data, dict):
                return data
        except Exception as exc:
            if last_err is None:
                last_err = exc
        search = search[:start_idx]

    if found_pair:
        raise ValueError(f"invalid JSON inside {START_MARKER} block: {last_err}")

    try:
        data = json.loads(trimmed)
        if isinstance(data, dict):
            return data
    except Exception:
        pass

    fences = re.findall(r"```(?:json)?\s*\n(.*?)```", trimmed, flags=re.DOTALL | re.IGNORECASE)
    for block in reversed(fences):
        try:
            data = json.loads(block.strip())
            if isinstance(data, dict):
                return data
        except Exception:
            continue

    raise ValueError(f"no valid {START_MARKER} block or JSON payload found in agent output")


def prepare_review_prompt(params: dict) -> dict:
    mode = os.environ.get("OPEN_CODE_REVIEW_MODE", "delegation").strip() or "delegation"
    parts = [
        "You are Open Code Review, an independent external code reviewer operating in delegation mode.",
        "Evaluate the diff carefully for correctness bugs, security vulnerabilities, race conditions, missing tests, and specification drift.",
        '- Report defects that must block merge as severity="blocking" and include them in blocking_findings.',
        '- Report minor improvements or style nits as severity="warning" or "info".',
        "- Set risk_flag=true with a clear risk_reason if human sign-off is required.",
        "",
    ]

    issue_num = params.get("issue_number") or 0
    issue_title = str(params.get("issue_title") or "").strip()
    round_num = params.get("round") or 0
    if issue_num or issue_title:
        parts.append("## Issue")
        if issue_num:
            parts.append(f"- Number: #{issue_num}")
        if issue_title:
            parts.append(f"- Title: {issue_title}")
        if round_num:
            parts.append(f"- Review Round: {round_num}")
        parts.append("")

    spec = str(params.get("spec_markdown") or "").strip()
    if spec:
        parts.extend(["## Specification", spec, ""])

    rules = str(params.get("project_rules") or "").strip()
    if rules:
        parts.extend(["## Project Rules", rules, ""])

    verify = str(params.get("verify_summary") or "").strip()
    if verify:
        parts.extend(["## Verification Summary", verify, ""])

    diff = str(params.get("diff_patch") or "").strip()
    if diff:
        parts.extend(["## Diff", "```diff", diff, "```", ""])

    parts.extend(
        [
            "## Required Output Format",
            f"End your review with a single JSON object wrapped strictly between {START_MARKER} and {END_MARKER}:",
            START_MARKER,
            json.dumps(
                {
                    "status": "done | failed",
                    "summary": "concise overall review assessment",
                    "blocking_findings": ["path/file.go:42: concise blocking defect"],
                    "warnings": ["non-blocking suggestion"],
                    "findings": [
                        {
                            "severity": "blocking | warning | info",
                            "file": "path/file.go",
                            "line": 42,
                            "message": "detail",
                        }
                    ],
                    "risk_flag": False,
                    "risk_reason": "",
                },
                indent=2,
            ),
            END_MARKER,
        ]
    )

    result = {
        "status": "done",
        "summary": f"open-code-review {mode} prompt prepared",
        "prompt": "\n".join(parts) + "\n",
    }
    if isinstance(params.get("usage"), dict):
        result["usage"] = params["usage"]
    return result


def parse_review_output(params: dict) -> dict:
    usage = params.get("usage") if isinstance(params.get("usage"), dict) else None
    raw_output = str(params.get("raw_agent_output") or "")
    try:
        parsed = extract_factory_json(raw_output)
    except Exception as exc:
        res = {"status": "failed", "summary": f"failed to parse open-code-review output: {exc}"}
        if usage is not None:
            res["usage"] = usage
        return res

    if usage is None and isinstance(parsed.get("usage"), dict):
        usage = parsed["usage"]

    blocking = []
    seen_blocking = set()
    warnings = []
    seen_warnings = set()
    findings = []

    def add_blocking(msg: str) -> None:
        m = msg.strip()
        if m and m not in seen_blocking:
            seen_blocking.add(m)
            blocking.append(m)

    def add_warning(msg: str) -> None:
        m = msg.strip()
        if m and m not in seen_warnings:
            seen_warnings.add(m)
            warnings.append(m)

    for item in parsed.get("blocking_findings") or []:
        if isinstance(item, str):
            add_blocking(item)

    for item in parsed.get("warnings") or []:
        if isinstance(item, str):
            add_warning(item)

    for f in parsed.get("findings") or []:
        if not isinstance(f, dict):
            continue
        msg = str(f.get("message") or "").strip()
        if not msg:
            continue
        sev = str(f.get("severity") or "warning").strip().lower()
        file_path = str(f.get("file") or "").strip()
        raw_line = f.get("line")
        try:
            line_no = int(raw_line) if raw_line not in (None, "") and not isinstance(raw_line, bool) else 0
        except (TypeError, ValueError):
            line_no = 0
        if line_no < 0:
            line_no = 0
        rule = str(f.get("rule") or "").strip()
        norm = {"severity": sev, "message": msg}
        if file_path:
            norm["file"] = file_path
        if line_no > 0:
            norm["line"] = line_no
        if rule:
            norm["rule"] = rule
        findings.append(norm)

        if file_path and line_no > 0:
            formatted = f"{file_path}:{line_no}: {msg}"
        elif file_path:
            formatted = f"{file_path}: {msg}"
        else:
            formatted = msg

        if sev in {"blocking", "blocker", "error", "critical", "high"}:
            add_blocking(formatted)
        else:
            add_warning(formatted)

    raw_status = str(parsed.get("status") or "").strip().lower()
    if blocking:
        status = "failed"
    elif raw_status in {"failed", "needs_human"}:
        status = raw_status
    else:
        status = "done"

    summary = str(parsed.get("summary") or "").strip()
    if not summary:
        if blocking:
            summary = f"open-code-review failed with {len(blocking)} blocking finding(s)"
        else:
            summary = "open-code-review passed with no blocking findings"

    res = {
        "status": status,
        "summary": summary,
        "risk_flag": bool(parsed.get("risk_flag", False)),
        "risk_reason": str(parsed.get("risk_reason") or "").strip(),
    }
    if blocking:
        res["blocking_findings"] = blocking
    if warnings:
        res["warnings"] = warnings
    if findings:
        res["findings"] = findings
    if usage is not None:
        res["usage"] = usage
    return res


def handle_agent_run(params: dict) -> dict:
    mode = str(params.get("mode") or "").strip().lower()
    if mode == "prepare":
        return prepare_review_prompt(params)
    if mode == "parse":
        return parse_review_output(params)
    if mode == "":
        if str(params.get("raw_agent_output") or "").strip():
            return parse_review_output(params)
        return prepare_review_prompt(params)
    raise ValueError(f"unsupported open-code-review agent.run mode {mode!r}")


def dispatch_rpc(req: dict) -> dict | None:
    req_id = req.get("id")
    is_notification = "id" not in req or req_id is None

    if req.get("jsonrpc") != JSONRPC_VERSION or not isinstance(req.get("method"), str) or not req["method"].strip():
        if is_notification:
            return None
        return {
            "jsonrpc": JSONRPC_VERSION,
            "id": req_id,
            "error": {"code": ERR_INVALID_REQUEST, "message": "invalid JSON-RPC 2.0 request"},
        }

    method = req["method"].strip()
    params = req.get("params")
    if params is None:
        params = {}
    if not isinstance(params, dict):
        if is_notification:
            return None
        return {
            "jsonrpc": JSONRPC_VERSION,
            "id": req_id,
            "error": {"code": ERR_INVALID_PARAMS, "message": "params must be a JSON object"},
        }

    try:
        if method == "plugin.manifest":
            result = MANIFEST
        elif method == "plugin.health":
            mode = os.environ.get("OPEN_CODE_REVIEW_MODE", "delegation").strip() or "delegation"
            result = {"ok": True, "detail": f"open-code-review ready (mode={mode})"}
        elif method == "agent.run":
            result = handle_agent_run(params)
        else:
            if is_notification:
                return None
            return {
                "jsonrpc": JSONRPC_VERSION,
                "id": req_id,
                "error": {"code": ERR_METHOD_NOT_FOUND, "message": f"method not found: {method}"},
            }
    except ValueError as exc:
        if is_notification:
            return None
        return {
            "jsonrpc": JSONRPC_VERSION,
            "id": req_id,
            "error": {"code": ERR_INVALID_PARAMS, "message": str(exc)},
        }
    except Exception as exc:
        if is_notification:
            return None
        return {
            "jsonrpc": JSONRPC_VERSION,
            "id": req_id,
            "error": {"code": ERR_INTERNAL_ERROR, "message": str(exc)},
        }

    if is_notification:
        return None
    return {"jsonrpc": JSONRPC_VERSION, "id": req_id, "result": result}


def serve_stdio() -> None:
    log("starting jsonrpc-stdio server")
    while True:
        line = sys.stdin.readline()
        if not line:
            break
        trimmed = line.strip()
        if not trimmed:
            continue
        try:
            req = json.loads(trimmed)
        except Exception as exc:
            resp = {
                "jsonrpc": JSONRPC_VERSION,
                "id": None,
                "error": {"code": ERR_PARSE_ERROR, "message": f"invalid JSON: {exc}"},
            }
            sys.stdout.write(json.dumps(resp) + "\n")
            sys.stdout.flush()
            continue

        if not isinstance(req, dict):
            resp = {
                "jsonrpc": JSONRPC_VERSION,
                "id": None,
                "error": {"code": ERR_INVALID_REQUEST, "message": "request must be a JSON object"},
            }
            sys.stdout.write(json.dumps(resp) + "\n")
            sys.stdout.flush()
            continue

        resp = dispatch_rpc(req)
        if resp is not None:
            sys.stdout.write(json.dumps(resp) + "\n")
            sys.stdout.flush()


MAX_RPC_BYTES = 4 * 1024 * 1024


class RPCHandler(BaseHTTPRequestHandler):
    timeout = 10

    def log_message(self, fmt: str, *args) -> None:
        log(fmt % args)

    def do_GET(self) -> None:
        if self.path == "/healthz":
            body = json.dumps({"ok": True}).encode("utf-8")
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            return
        self.send_error(404, "not found")

    def do_POST(self) -> None:
        if self.path != "/rpc":
            self.send_error(404, "not found")
            return
        raw_len = self.headers.get("Content-Length")
        if raw_len is None:
            length = 0
        else:
            try:
                length = int(raw_len)
            except ValueError:
                self.send_error(400, "invalid Content-Length")
                return
        if length < 0:
            self.send_error(400, "invalid Content-Length")
            return
        if length > MAX_RPC_BYTES:
            self.send_error(413, "request body too large")
            return
        raw = self.rfile.read(length)
        try:
            req = json.loads(raw.decode("utf-8"))
        except Exception as exc:
            resp = {
                "jsonrpc": JSONRPC_VERSION,
                "id": None,
                "error": {"code": ERR_PARSE_ERROR, "message": f"invalid JSON: {exc}"},
            }
            self._write_json(200, resp)
            return

        if not isinstance(req, dict):
            resp = {
                "jsonrpc": JSONRPC_VERSION,
                "id": None,
                "error": {"code": ERR_INVALID_REQUEST, "message": "request must be a JSON object"},
            }
            self._write_json(200, resp)
            return

        resp = dispatch_rpc(req)
        if resp is None:
            self.send_response(204)
            self.end_headers()
            return
        self._write_json(200, resp)

    def _write_json(self, status: int, payload: dict) -> None:
        body = json.dumps(payload).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def serve_http(addr: str) -> None:
    host, _, port_str = addr.rpartition(":")
    if not host:
        host = "0.0.0.0"
    port = int(port_str or "8080")
    server = ThreadingHTTPServer((host, port), RPCHandler)
    log(f"listening http rpc on {host}:{port}")
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    if os.environ.get("OCR_HTTP_MODE") == "1":
        serve_http(os.environ.get("OCR_LISTEN_ADDR", "0.0.0.0:8080"))
    else:
        serve_stdio()
PY

exec python3 -u -c "$OCR_SERVER_PY"
