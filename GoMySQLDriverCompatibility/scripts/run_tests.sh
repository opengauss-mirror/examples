#!/usr/bin/env bash
set -u
cd "$(dirname "$0")/.." || exit 1
mkdir -p results

pattern="${1:-.}"
ts="$(date +%Y%m%d_%H%M%S)"
safe="${pattern//[^A-Za-z0-9_]/_}"
log="results/${ts}_${safe}.log"

echo "==> go test -v -count=1 -run '$pattern' ./tests"
echo "==> 日志: $log"
echo

# -count=1 禁用测试缓存，保证每次都真的连数据库
go test -v -count=1 -run "$pattern" ./tests 2>&1 | tee "$log"
status=${PIPESTATUS[0]}

echo
echo "================= 汇总 ================="
echo "日志文件      : $log"
echo "go test 退出码: $status  (0=全部通过)"
echo "--- PASS      : $(grep -c -- '--- PASS' "$log")"
echo "--- FAIL      : $(grep -c -- '--- FAIL' "$log")"
echo "--- SKIP      : $(grep -c -- '--- SKIP' "$log")"
echo "[OBSERVE] 条数: $(grep -c '\[OBSERVE\]' "$log")"
echo "[KNOWN]   条数: $(grep -c '\[KNOWN-' "$log")"
echo "[DIFF]    条数: $(grep -c '\[DIFF\]' "$log")   ← 清单之外的新问题"
echo
echo "--- FAIL 明细 ---"
grep -- '--- FAIL' "$log" || echo "(无)"
echo
echo "--- [DIFF] 明细（清单之外的新差异，需逐条分析） ---"
grep '\[DIFF\]' "$log" || echo "(无)"
echo
echo "--- 已立案问题本次复现情况 ---"
grep -o '\[KNOWN-[A-Za-z0-9-]*\]' "$log" | sort | uniq -c || echo "(无)"
echo
echo "查看观察项: grep OBSERVE $log"
exit "$status"
