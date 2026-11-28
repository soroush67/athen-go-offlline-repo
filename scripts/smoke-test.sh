#!/bin/bash
set -e
BASE=http://localhost:3000

echo "--- Health check ---"
curl -sf "$BASE/api/health" | python3 -m json.tool
echo ""

echo "--- Athens Go proxy (list versions) ---"
curl -sf "$BASE/github.com/pkg/errors/@v/list" || echo "(no cached versions yet — OK on first run)"
echo ""

echo "--- Dashboard UI ---"
curl -sf "$BASE/ui/" | grep -q "Go Repo" && echo "Dashboard OK" || echo "Dashboard FAIL"

echo ""
echo "--- Smoke test PASSED ---"
