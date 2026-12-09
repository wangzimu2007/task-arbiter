# Git 凭据（GitHub）配置说明

> 目标：本机**所有仓库、所有会话/模型**执行 `git push` 时都自动使用同一个 GitHub token，不再出现「新 token 不生效」「GCM 用旧 token」「其它目录取不到凭据」的问题。

## 结论（当前本机状态）

- token 存在：`%LOCALAPPDATA%\arbiter\git-token.dpapi`
  - 内容：`{username, token}` JSON，经 **Windows DPAPI（当前用户作用域）** 加密；不是明文。
- helper：`%LOCALAPPDATA%\arbiter\git-credential-arbiter.ps1`
- 全局 Git 配置（`C:\Users\<用户>\.gitconfig`）：
  ```ini
  [credential "https://github.com"]
      helper = !powershell -NoProfile -ExecutionPolicy Bypass -File "$LOCALAPPDATA/arbiter/git-credential-arbiter.ps1"
  [credential]
      ghAuth = false
  ```
  - `credential.https://github.com.helper` 是 **URL 专用**配置：github.com 只用我们的 helper，GCM/gh 的旧 token 不参与。
  - `credential.ghAuth=false`：禁止 GCM 读取 GitHub CLI 的凭据（历史上就是它把新 token 顶掉）。
- 结果：任意目录、任意会话执行 `git credential fill`（host=github.com）都能取到同一个 token；`git push` 不再需要交互。

## 轮换 token（唯一需要人做的步骤）

1. GitHub → Settings → Developer settings → Personal access tokens → **Generate new token (classic)**
   - Name：`task-arbiter-ci-<日期>`
   - Scopes：**`repo`**（私有仓库必需；公开仓库可用 `public_repo`）+ **`workflow`**
2. **不要**把 token 贴进聊天/卡/文档；用 `tools\secret.ps1 -Set -Name git-github-token -FromClipboard` 存入 DPAPI（脚本会清空剪贴板）。
3. 需要给 setup 脚本读取时，用 `tools\secret.ps1 -Get -Name git-github-token` 放回剪贴板；在本仓库执行：
   ```powershell
   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\setup-git-credentials.ps1
   ```
   脚本会：读剪贴板 → 校验格式与 scope → DPAPI 写入 → 安装 helper → 配置全局 Git → 在临时目录验证 → 清空剪贴板（掩码输出，不打印 token）。
4. 完成后所有会话自动生效，无需重启。

## 新机器 / 其它 Windows 用户

- DPAPI 与 Windows 用户绑定：**换用户/换机器必须重新跑一次 `setup-git-credentials.ps1`**。
- 若把仓库复制到别的机器，只复制代码；token 文件不要拷贝（拷了也解不开，且不建议传播）。

## gh CLI 说明

- `gh` 走自己的凭据存储（Windows Credential Manager 的 `gh:github.com:*`），与 Git 的 helper 是两套。
- `gh auth login --with-token` 要求 token 带 **`read:org`**；仅 `repo`+`workflow` 的 token 会报 `missing required scope 'read:org'`。
- 如果用 gh：给 token 加 `read:org` 后执行 `setup-git-credentials.ps1 -ConfigureGh`，或直接 `gh auth login -h github.com` 浏览器登录。
- **Git push 不依赖 gh**，gh 未登录不影响本方案。

## 安全边界

- token 受 Windows DPAPI 当前用户保护；**同一 Windows 用户下的任何进程都能解密**（这是本机信任边界，不是跨用户/跨机器保护）。
- helper 只在 `github.com` 的 Git 凭据协议中被调用；不打印、不写日志、不落明文。
- 不要把 `git-token.dpapi`、`.gitconfig` 里的任何 token、或 `gh` 凭据提交到仓库；`ci-gate.ps1` 的 secret 扫描会检查常见 token 形态。
- 撤销：GitHub 删除 token → 本机 `git credential-arbiter.ps1 erase`（或删掉 dpapi 文件）→ 重新跑 setup。

## 排障

| 现象 | 原因/处理 |
|---|---|
| `git push` 提示 `refusing to allow ... without 'workflow' scope` | token 缺 `workflow`，重新生成并跑 setup |
| `git push` 用旧 token | 检查 `git config --global --get-all credential.https://github.com.helper` 是否为我们 helper；`credential.ghAuth` 是否为 false |
| 其它目录 `git credential fill` 为空 | 全局配置未生效：重跑 setup；确认 `~/.gitconfig` 存在对应段 |
| `gh` 报 token invalid | gh 需要 `read:org` 或浏览器登录，与 Git 无关 |
| `ls-remote` 网络重置 | 网络/VPN 波动，重试；与凭据无关 |
