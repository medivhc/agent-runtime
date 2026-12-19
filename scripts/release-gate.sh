#!/usr/bin/env bash
# One-command release gate: format, build, vet, tests, contracts, modules,
# product acceptance, release demo, and release archives.
#
#   bash scripts/release-gate.sh
#   RELEASE_GATE_FAST=1 bash scripts/release-gate.sh   # skip heavy stages
#
# Results are written to out/release-gate/ (gitignored):
#   out/release-gate/release-gate-report.md
#   out/release-gate/release-gate-report.json
#   out/release-gate/logs/<stage>.log
#
# Full mode (default) runs:
#   fmt build vet test contract modules quickstart acceptance demo release report
# Fast mode skips acceptance, demo and release; it is intended for a quick
# pre-commit check or a constrained CI runner.
#
# The release stage builds every archive, verifies SHA256SUMS and release.json,
# unpacks each archive, and runs `version` plus `doctor` from the native
# linux/amd64 artifact.
#
# Environment:
#   RELEASE_GATE_OUT                        report/artifact root
#                                           (default out/release-gate)
#   RELEASE_GATE_FAST=1                     skip acceptance/demo/release
#   RELEASE_GATE_SKIP_RELEASE=1             skip only the release archive stage
#   RELEASE_GATE_TARGETS                    forwarded to scripts/release.sh
#   RELEASE_GATE_ACCEPTANCE_AGENT_PORT      acceptance runtime port (18619)
#   RELEASE_GATE_ACCEPTANCE_MOCK_PORT       acceptance mock port (18620)
#   RELEASE_GATE_DEMO_AGENT_PORT            release-demo runtime port (18629)
#   RELEASE_GATE_DEMO_MOCK_PORT             release-demo mock port (18630)
#   RELEASE_GATE_KEEP=1                     keep the unpacked artifacts
#
# Exit status is 0 only when every enabled stage passes.
set -euo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$ROOT"

if ! command -v go >/dev/null 2>&1 && [[ -x /usr/local/go/bin/go ]]; then
    export PATH=/usr/local/go/bin:$PATH
fi

OUT=${RELEASE_GATE_OUT:-$ROOT/out/release-gate}
LOGDIR=$OUT/logs
STAGES_TSV=$OUT/stages.tsv
FAST=${RELEASE_GATE_FAST:-0}
SKIP_RELEASE=${RELEASE_GATE_SKIP_RELEASE:-0}
KEEP=${RELEASE_GATE_KEEP:-0}
VERSION=$(tr -d '[:space:]' <VERSION)
COMMIT=$(git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE=$(date -u '+%Y-%m-%dT%H:%M:%SZ')
STARTED_AT=$BUILD_DATE
ACCEPTANCE_AGENT_PORT=${RELEASE_GATE_ACCEPTANCE_AGENT_PORT:-18619}
ACCEPTANCE_MOCK_PORT=${RELEASE_GATE_ACCEPTANCE_MOCK_PORT:-18620}
DEMO_AGENT_PORT=${RELEASE_GATE_DEMO_AGENT_PORT:-18629}
DEMO_MOCK_PORT=${RELEASE_GATE_DEMO_MOCK_PORT:-18630}

STAGE_NAMES=()
STAGE_STATUS=()
STAGE_MS=()
STAGE_NOTES=()
FAILED=0

mkdir -p "$OUT" "$LOGDIR"
: >"$STAGES_TSV"

fail() {
    echo "release-gate: $*" >&2
    exit 2
}

need() {
    command -v "$1" >/dev/null 2>&1 || fail "missing command: $1"
}

now_ns() { date +%s%N; }

run_stage() {
    local name=$1
    shift
    local log="$LOGDIR/$name.log"
    local start end rc ms status
    echo "release-gate: ----- $name -----"
    start=$(now_ns)
    set +e
    "$@" 2>&1 | tee "$log"
    rc=${PIPESTATUS[0]}
    set -e
    end=$(now_ns)
    ms=$(((end - start) / 1000000))
    if [[ $rc -eq 0 ]]; then
        status=pass
    else
        status=fail
    fi
    STAGE_NAMES+=("$name")
    STAGE_STATUS+=("$status")
    STAGE_MS+=("$ms")
    STAGE_NOTES+=("$log")
    printf '%s\t%s\t%s\t%s\n' "$name" "$status" "$ms" "$log" >>"$STAGES_TSV"
    echo "release-gate: $name: $status (${ms}ms)"
    return $rc
}

record_skip() {
    local name=$1 reason=$2
    STAGE_NAMES+=("$name")
    STAGE_STATUS+=("skipped")
    STAGE_MS+=("0")
    STAGE_NOTES+=("$reason")
    printf '%s\tskipped\t0\t%s\n' "$name" "$reason" >>"$STAGES_TSV"
    echo "release-gate: $name: skipped ($reason)"
}

maybe_run() {
    local name=$1 fn=$2
    if [[ $FAILED -ne 0 ]]; then
        record_skip "$name" "earlier stage failed"
        return 0
    fi
    run_stage "$name" "$fn" || FAILED=1
}

stage_fmt() {
    local files
    files=$(git ls-files -z -- '*.go' | xargs -0 -r gofmt -l)
    if [[ -n "$files" ]]; then
        echo "release-gate: gofmt found unformatted files:" >&2
        echo "$files" >&2
        return 1
    fi
    echo "gofmt: clean"
}

stage_build() {
    go build ./...
}

stage_vet() {
    go vet ./...
}

stage_test() {
    go test ./... -count=1
}

stage_contract() {
    AGENT_RUNTIME_CONTRACT_STRICT=1 \
        go test ./internal/api -run 'Contract|Fail' -count=1
}

stage_modules() {
    go mod download all

    # Derive the pinned tracekit version from go.mod so upgrading the
    # dependency never leaves this gate checking a stale version. Both the
    # require and replace directives must agree.
    local tk_version
    tk_version=$(awk '
        $1 == "require" && $2 == "medivhc/tracekit" { req = $3 }
        $1 == "medivhc/tracekit" && $2 ~ /^v/ { req = $2 }
        $1 == "replace" && $2 == "medivhc/tracekit" && $3 == "=>" { rep = $5 }
        END {
            if (req == "" || rep == "" || req != rep) {
                printf "go.mod: tracekit require (%s) and replace (%s) must pin the same version\n", req, rep > "/dev/stderr"
                exit 1
            }
            print req
        }
    ' go.mod) || return 1
    echo "tracekit pinned version: ${tk_version}"

    local out rc unexpected
    set +e
    out=$(go mod verify 2>&1)
    rc=$?
    set -e
    if [[ $rc -eq 0 ]]; then
        echo "$out"
    else
        # tracekit's module path has no domain; go.mod redirects it to the
        # tagged GitHub module. `go mod verify` cannot resolve the redirected
        # path, so accept that one diagnostic and verify the rest separately.
        unexpected=$(printf '%s\n' "$out" |
            grep -vF "medivhc/tracekit ${tk_version}: missing ziphash" |
            grep -v '^$' || true)
        if [[ -n "$unexpected" ]]; then
            echo "$out" >&2
            return 1
        fi

        local tmp
        tmp=$(mktemp -d)
        cp go.mod go.sum "$tmp/"
        (
            cd "$tmp"
            go mod edit -droprequire=medivhc/tracekit
            go mod edit -dropreplace=medivhc/tracekit
            go mod verify
        )
        rm -rf "$tmp"

        local json sum gomod
        json=$(go mod download -json "github.com/medivhc/tracekit@${tk_version}")
        sum=$(printf '%s' "$json" |
            python3 -c 'import json,sys; print(json.load(sys.stdin)["Sum"])')
        gomod=$(printf '%s' "$json" |
            python3 -c 'import json,sys; print(json.load(sys.stdin)["GoModSum"])')
        grep -qxF "github.com/medivhc/tracekit ${tk_version} $sum" go.sum ||
            fail "go.sum is missing the tracekit module sum $sum"
        grep -qxF "github.com/medivhc/tracekit ${tk_version}/go.mod $gomod" go.sum ||
            fail "go.sum is missing the tracekit go.mod sum $gomod"
        echo "tracekit ${tk_version}: redirected module sum verified"
    fi

    go mod tidy
    git diff --exit-code -- go.mod go.sum
}

stage_quickstart() {
    make quickstart
}

stage_acceptance() {
    ACCEPTANCE_AGENT_PORT=$ACCEPTANCE_AGENT_PORT \
    ACCEPTANCE_MOCK_PORT=$ACCEPTANCE_MOCK_PORT \
    ACCEPTANCE_OUT="$OUT/acceptance" \
        make acceptance
}

stage_demo() {
    # The --check comparison expects the default report path.
    RELEASE_DEMO_AGENT_PORT=$DEMO_AGENT_PORT \
    RELEASE_DEMO_MOCK_PORT=$DEMO_MOCK_PORT \
        make release-demo
}

stage_release() {
    local dist="$OUT/artifacts"
    local unpack="$OUT/unpack"
    rm -rf "$dist" "$unpack"
    mkdir -p "$dist" "$unpack"

    RELEASE_DIR="$dist" \
    RELEASE_VERSION="$VERSION" \
    RELEASE_COMMIT="$COMMIT" \
    RELEASE_BUILD_DATE="$BUILD_DATE" \
        bash scripts/release.sh

    (cd "$dist" && sha256sum -c SHA256SUMS)

    python3 - "$dist" <<'PY'
import hashlib
import json
import os
import sys

dist = sys.argv[1]
with open(os.path.join(dist, "release.json")) as f:
    manifest = json.load(f)
if not manifest.get("artifacts"):
    raise SystemExit("release.json has no artifacts")
for artifact in manifest["artifacts"]:
    path = os.path.join(dist, artifact["file"])
    if not os.path.isfile(path):
        raise SystemExit("missing artifact: " + path)
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    if h.hexdigest() != artifact["sha256"]:
        raise SystemExit("sha256 mismatch for " + path)
print("release.json: %d artifacts verified" % len(manifest["artifacts"]))
PY

    python3 - "$dist" "$unpack" <<'PY'
import json
import os
import subprocess
import sys

dist, unpack = sys.argv[1], sys.argv[2]
with open(os.path.join(dist, "release.json")) as f:
    manifest = json.load(f)
required = ["README.md", "CHANGELOG.md", "RELEASE_NOTES.md", "VERSION",
            "config.example.json", "docs/release.md"]
for artifact in manifest["artifacts"]:
    target = artifact["target"]
    os_name, arch = target.split("/", 1)
    exe = "agent-runtime.exe" if os_name == "windows" else "agent-runtime"
    dest = os.path.join(unpack, target.replace("/", "_"))
    os.makedirs(dest, exist_ok=True)
    subprocess.run(["tar", "-xzf", os.path.join(dist, artifact["file"]),
                    "-C", dest], check=True)
    binary = os.path.join(dest, exe)
    if not os.path.isfile(binary):
        raise SystemExit("missing %s in %s" % (exe, artifact["file"]))
    if os_name != "windows" and not os.access(binary, os.X_OK):
        raise SystemExit("%s is not executable" % binary)
    for rel in required:
        if not os.path.isfile(os.path.join(dest, rel)):
            raise SystemExit("missing %s in %s" % (rel, artifact["file"]))
print("archives: %d unpacked and checked" % len(manifest["artifacts"]))
PY

    local native="$unpack/linux_amd64/agent-runtime"
    [[ -x "$native" ]] || {
        echo "release-gate: native linux/amd64 binary missing" >&2
        return 1
    }
    local got
    got=$("$native" version)
    echo "version: $got"
    [[ "$got" == "$VERSION ($COMMIT)"* ]] || {
        echo "release-gate: version output mismatch: want $VERSION ($COMMIT)" >&2
        return 1
    }
    AGENT_RUNTIME_DATA_DIR="$OUT/unpack/doctor/data" \
    AGENT_RUNTIME_WORKSPACE_ROOT="$OUT/unpack/doctor/workspaces" \
    AGENT_RUNTIME_SANDBOX_ENABLED=false \
        "$native" doctor

    if [[ $KEEP -ne 1 ]]; then
        rm -rf "$unpack"
    fi
}

write_report() {
    local dirty branch
    dirty=$(git status --porcelain --untracked-files=no 2>/dev/null |
        grep -q . && echo yes || echo no)
    branch=$(git symbolic-ref -q --short HEAD 2>/dev/null || echo detached)
    local overall=pass
    [[ $FAILED -eq 0 ]] || overall=fail

    VERSION="$VERSION" COMMIT="$COMMIT" BRANCH="$branch" DIRTY="$dirty" \
    STARTED_AT="$STARTED_AT" OVERALL="$overall" FAST="$FAST" \
    OUT="$OUT" STAGES_TSV="$STAGES_TSV" KERNEL="$(uname -sr)" \
    ARCH="$(uname -m)" HOSTNAME="$(hostname 2>/dev/null || echo unknown)" \
    GOVER="$(go version 2>/dev/null | awk '{print $3}')" \
    python3 - <<'PY'
import json
import os
import sys


def env(name, default=""):
    return os.environ.get(name, default)


def read_stages(path):
    stages = []
    if not os.path.exists(path):
        return stages
    with open(path) as f:
        for line in f:
            line = line.rstrip("\n")
            if not line:
                continue
            name, status, ms, note = line.split("\t", 3)
            stages.append({"name": name, "status": status,
                           "duration_ms": int(ms), "note": note})
    return stages


def read_manifest(out):
    path = os.path.join(out, "artifacts", "release.json")
    if not os.path.exists(path):
        return None
    try:
        with open(path) as f:
            return json.load(f)
    except (OSError, ValueError):
        return None


stages = read_stages(env("STAGES_TSV"))
manifest = read_manifest(env("OUT"))
overall = env("OVERALL", "fail")
doc = {
    "version": env("VERSION"),
    "commit": env("COMMIT"),
    "branch": env("BRANCH"),
    "git_dirty": env("DIRTY") == "yes",
    "started_at": env("STARTED_AT"),
    "mode": "fast" if env("FAST") == "1" else "full",
    "host": {
        "hostname": env("HOSTNAME"),
        "kernel": env("KERNEL"),
        "arch": env("ARCH"),
        "go": env("GOVER"),
    },
    "overall": overall,
    "stages": stages,
    "release": manifest,
    "reports": {
        "acceptance": os.path.join(env("OUT"), "acceptance",
                                   "acceptance-report.json"),
        "release_demo": os.path.join("out", "release-demo",
                                     "release-demo.json"),
    },
}
json_path = os.path.join(env("OUT"), "release-gate-report.json")
with open(json_path, "w") as f:
    json.dump(doc, f, indent=2, sort_keys=True)
    f.write("\n")


def fmt_ms(ms):
    if ms < 1000:
        return "%d ms" % ms
    return "%.1f s" % (ms / 1000.0)


lines = [
    "# agent-runtime release gate report",
    "",
    "- version: `%s`" % doc["version"],
    "- commit: `%s` (branch `%s`, dirty=%s)" %
    (doc["commit"], doc["branch"], doc["git_dirty"]),
    "- started: `%s` (mode: %s)" % (doc["started_at"], doc["mode"]),
    "- host: `%s` / `%s` / `%s` / `%s`" %
    (doc["host"]["hostname"], doc["host"]["kernel"],
     doc["host"]["arch"], doc["host"]["go"]),
    "- overall: **%s**" % doc["overall"].upper(),
    "",
    "## Stages",
    "",
    "| stage | result | duration | note |",
    "|---|---|---|---|",
]
for stage in stages:
    lines.append("| %s | %s | %s | `%s` |" % (
        stage["name"], stage["status"], fmt_ms(stage["duration_ms"]),
        stage["note"]))
lines += ["", "## Release artifacts", ""]
if manifest:
    lines.append("- manifest: `%s`" % os.path.join(env("OUT"), "artifacts",
                                                   "release.json"))
    lines.append("- artifacts: %d" % len(manifest.get("artifacts", [])))
    lines += ["", "| target | file | sha256 |", "|---|---|---|"]
    for artifact in manifest.get("artifacts", []):
        lines.append("| %s | `%s` | `%s` |" % (
            artifact["target"], artifact["file"], artifact["sha256"]))
else:
    lines.append("_release stage not run_")
lines += [
    "",
    "## Product reports",
    "",
    "- acceptance: `%s`" % doc["reports"]["acceptance"],
    "- release demo: `%s`" % doc["reports"]["release_demo"],
    "",
]
md_path = os.path.join(env("OUT"), "release-gate-report.md")
with open(md_path, "w") as f:
    f.write("\n".join(lines) + "\n")
print("release-gate: report %s" % md_path)
print("release-gate: report %s" % json_path)
PY
}

need go
need python3
need git
need tar
need sha256sum
need make
[[ -n "$VERSION" ]] || fail "empty VERSION"

maybe_run fmt stage_fmt
maybe_run build stage_build
maybe_run vet stage_vet
maybe_run test stage_test
maybe_run contract stage_contract
maybe_run modules stage_modules
maybe_run quickstart stage_quickstart

if [[ "$FAST" == "1" ]]; then
    record_skip acceptance "RELEASE_GATE_FAST=1"
    record_skip demo "RELEASE_GATE_FAST=1"
    record_skip release "RELEASE_GATE_FAST=1"
else
    maybe_run acceptance stage_acceptance
    maybe_run demo stage_demo
    if [[ "$SKIP_RELEASE" == "1" ]]; then
        record_skip release "RELEASE_GATE_SKIP_RELEASE=1"
    else
        maybe_run release stage_release
    fi
fi

write_report
echo "release-gate: overall $([[ $FAILED -eq 0 ]] && echo pass || echo fail)"
[[ $FAILED -eq 0 ]] || exit 1
