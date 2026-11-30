#!/bin/sh
# Acceptance run: build, test, demo with interruption, resume, verify,
# corrupt-input handling and repeat verification.
set -e
cd "$(dirname "$0")/.."

go mod tidy
go test ./...
go build -o /tmp/mediapack ./cmd/mediapack

rm -rf /tmp/mp-demo /tmp/mp-bad
/tmp/mediapack demo --out /tmp/mp-demo --seed 17 --interrupt-after 2
/tmp/mediapack resume --dir /tmp/mp-demo
/tmp/mediapack verify --dir /tmp/mp-demo

set +e
/tmp/mediapack demo --out /tmp/mp-bad --seed 17 --corrupt mxf-klv-length
code=$?
set -e
if [ "$code" -ne 2 ]; then
    echo "corrupt demo: want exit 2, got $code" >&2
    exit 1
fi

/tmp/mediapack verify --dir /tmp/mp-demo --repeat 2
echo "acceptance: ok"
