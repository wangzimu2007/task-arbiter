// 失败任务重试 UI 的静态契约测试（2026-12-03）。
// 不启动浏览器：锁住关键 DOM/函数/文案，防止按行补丁再次把入口或 i18n 弄丢。
const fs = require("fs");
const path = require("path");

const html = fs.readFileSync(path.join(__dirname, "dist", "index.html"), "utf8");
let failed = 0;
function check(name, cond) {
  if (cond) {
    console.log("  OK " + name);
  } else {
    failed++;
    console.log("  FAIL " + name);
  }
}

check("失败任务折叠区存在", /id="foldFailed"/.test(html) && /data-tab="tasks"/.test(html));
check("失败任务 tbody/空态存在", /id="failedTasks"/.test(html) && /fold\.emptyFailed/.test(html));
check("失败任务渲染包含重试按钮", /data-retry="\$\{id\}"/.test(html));
check("重试按钮调用 App.ResetTask", /window\.go\.main\.App\.ResetTask\(rt\.dataset\.retry\)/.test(html));
check("重试有二次确认", /task\.retryConfirmTitle/.test(html) && /task\.retryConfirmBody/.test(html));
check("失败任务只筛 failed/done+reportedFailure", /x\.status === "failed" \|\| \(x\.status === "done" && x\.reportedFailure\)/.test(html));
check("建任务表单暴露重试次数", /id="ntMaxAttempts"/.test(html) && /value="1"/.test(html));
check("建任务表单暴露重试间隔", /id="ntRetryDelay"/.test(html) && /value="60"/.test(html));
check("payload 校验 maxAttempts 1..5", /maxAttempts < 1 \|\| maxAttempts > 5/.test(html));
check("payload 校验 retryDelaySec 30..600", /retryDelaySec < 30 \|\| retryDelaySec > 600/.test(html));
check("attempts=1 时不发送重试字段", /if \(maxAttempts > 1\) \{ body\.maxAttempts = maxAttempts; body\.retryDelaySec = retryDelaySec; \}/.test(html));
check("提交时带上重试字段", /maxAttempts: pick\("ntMaxAttempts"\)/.test(html) && /retryDelaySec: pick\("ntRetryDelay"\)/.test(html));
check("中英文案齐全", /"task\.retry": "重试"/.test(html) && /"task\.retry": "Retry"/.test(html) && /"fold\.failed": "失败任务"/.test(html) && /"fold\.failed": "Failed tasks"/.test(html));

check("全部任务折叠区/搜索存在", /id="foldAllTasks"/.test(html) && /id="allTaskSearch"/.test(html) && /id="allTasks"/.test(html));
check("全部任务可复用失败任务重试", /data-retry="\$\{id\}"/.test(html));

if (failed) {
  console.error("retry.test.js: " + failed + " 项失败");
  process.exit(1);
}
console.log("retry.test.js: OK");
