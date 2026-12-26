# wayneblacktea 維運

線上服務怎麼查、production DB 怎麼連。**按需閱讀** —— 要查線上跑什麼、部署失敗了、或要直連 DB 時。

## Railway production

部署在 **Railway**(Project `wayneblacktea` / Environment `production` / Service `wayneblacktea`),由 master 觸發。CLI:`railway status` / `railway logs` / `railway variables` / `railway deployment list`。

**問「線上是什麼狀態」一律走 `railway` CLI,NEVER 用 `lsof -i :PORT` / `curl localhost` 回答。**
MCP 設定裡寫的是 `http://127.0.0.1:<port>/mcp`,很容易看到就一路追下去 —— 但那是「這台機器怎麼連」,不是「服務跑在哪」。本機沒東西在聽不代表線上沒跑,反之亦然。

**問「線上跑哪個版本 / 哪個 commit」→ 讀 MCP resource `wayneblacktea://system/build-info`**(Claude Code 用 `ReadMcpResourceTool`)。它是 resource 不是 tool,`tools/list` 與 `expand_tools` 的分組都列不到它,只找 tool 會誤以為沒有版本機制。`railway deployment list` 只答部署成功沒,NEVER 拿它或讀碼推線上版本。欄位意思與 `version` / `build_id` 的分工 → README「Checking what's running」。

### 發版:每一支 PR merge 都要一個版號

版號 = `v<世代>.<x>.<PR 號>+<merge 日期 YYYYMMDD,台北時間>`,例 `v2.1.230+20261205`。

- **世代**(第一位)= master 目前的世代,現在是 2;WBT 3.0 全部開發完的那支 PR 才升 3,升了不回頭。Go 規定主版號 ≥2 的 tag 要配 module path 尾巴 `/vN`(https://go.dev/ref/mod#major-version-suffixes),所以升世代的那支 PR 要同時改 module path。
- **x**(第二位):`feat` PR 讓 x +1;`fix` / `chore` / `docs` / `refactor` 只換 PR 號,x 不動。類型看 PR 標題的 Conventional Commits 前綴(https://www.conventionalcommits.org/)。
- **第三位 = PR 號**,版號一看就知道是哪支 PR。
- `+` 後面是 semver 的 build metadata(https://semver.org/#spec-item-10),只給人看、不影響排序。

每支 PR merge 到 master 之後,Lead 在同一輪做完四步:

1. 定版號:上一版讀 `wayneblacktea://system/build-info` 的 `version`;merge 日期取 `gh pr view <N> --json mergedAt`(UTC)換成台北日期。
2. 在 merge commit 上打 tag `v<世代>.<x>.<PR 號>` 並推到 GitHub。tag 不帶 `+日期` —— Go module 版本不收 build metadata(https://go.dev/ref/mod#versions)。
3. `railway variable set 'WBT_VERSION=v<世代>.<x>.<PR 號>+<merge 日期>'`(會觸發重新部署)。
4. 部署完讀 `wayneblacktea://system/build-info`:`version` 等於第 3 步那串、`commit` 等於 merge commit,兩者都對才算發版完成。

只打 tag 不改變數,線上照樣回 `v0.0.0-<建置時間>-<commit12>`;忘了改變數,線上會顯示上一版的號,看起來像真的、比 `v0.0.0` 更容易誤判 —— 所以第 4 步不可省。

**auto-deploy 斷掉時的重連是 maintainer-only 動作** —— Railway 的 GitHub OAuth 重新授權要在瀏覽器裡做,代不了。所以「merge 完自動部署」不成立時,正確反應是回報並請 maintainer 重連,不是反覆 `railway up` 硬推;在重連之前,每次 merge 都要手動 `railway up`。

### 部署失敗時先查什麼

**Discord bot 起不來已經不會再讓整台 server 陪葬**(PR #185)。`startDiscordBotIfConfigured`(`cmd/server/main.go:645`)現在有三條不致命的路:`DISCORD_ENV=local`(`:646-649`)、沒有 token(`:653-654`)、以及 `Start()` 失敗轉 `degraded`。只有 `New()` 失敗仍然致命 —— 那是 env 設錯(例如有 token 卻空白名單),修得掉,應該吵。

代價是**那個故障現在是安靜的**:以前 Discord 掛會讓部署 FAILED,現在只會變成一個欄位。那個欄位是唯一的替代訊號:

`$RAILWAY_PUBLIC_DOMAIN` 取值(唯讀,不會誤觸發新網域):`railway variables --json | jq -r '.RAILWAY_PUBLIC_DOMAIN'`

```bash
curl -s -H "X-API-Key: $API_KEY" https://$RAILWAY_PUBLIC_DOMAIN/api/health/discord
```

路由註冊在 `cmd/server/main.go:304`,四態 `starting` / `ok` / `degraded` / `unconfigured`,**一律回 200** —— 所以不能用 HTTP 狀態碼判,要讀 body 的 `status` 欄位。它在 `api` group 內,不帶 `X-API-Key` 回 401。

**`degraded` 可能只是暫時的,要看 `detail`**(`startBotAndHealth` 的背景重試,`cmd/server/main.go` 的 `discordStartRetry`)[F1208-109]。`Start()` 失敗後會以退避重試,最多 10 次(等待 30s、1m、2m、4m、8m、之後每次 10m,合計約 55 分鐘),成功就回 `ok`、`detail` 清空。`detail` 的格式決定要不要處理:

| `detail` 開頭 | 意思 | 要做什麼 |
|---|---|---|
| `start attempt N/10 failed, retrying in …` | 第 N 次失敗,正在等下一次 | 先等,不用動 |
| `start attempt N/10 timed out after …` | 第 N 次嘗試卡住還沒回,回來後結果照常生效 | 先等 |
| `start failed after 10 attempts: …` | 次數用盡,不會再試 | 重新部署或重啟(Cloudflare 對 gateway 的 429 封鎖可能比 55 分鐘久,持續時間未驗證) |
| `start panicked: …` | 程式 bug,不重試 | 查 log 的 stack,修碼 |

log 裡每次失敗都有 `discord bot: Start failed` 前綴、成功有 `discord bot started`。

⚠ **event handler goroutine 的 panic 仍未涵蓋**。discordgo 每個回呼跑在自己的 goroutine(`event.go` 的 `go eh.eventHandler.Handle(...)`),而該 library 全樹 `recover()` 零命中;`echolog.Recover()` 是 echo middleware,接不到那些 goroutine。那條路還是會殺掉整台 server。

### 退回上一版:資料庫已經升級過時

伺服器啟動時會自己跑 migration。舊版程式不認得新版加的 migration,直接部署回去會開不起來:`auto-migrate: … no migration found for version <N>`。`WBT_AUTO_MIGRATE=false` 讓它跳過這一步。

⚠ **NEVER 按 Railway 的 Rollback**:它把環境變數也退回那次部署當時的值,剛設的 `WBT_AUTO_MIGRATE` 會不見(https://docs.railway.com/guides/deployment-actions )。要從舊版原始碼重新部署,用現在的變數:

```bash
railway variable set 'WBT_AUTO_MIGRATE=false' --skip-deploys
railway variable set 'WBT_VERSION=<要退回的那一版的版號>' --skip-deploys
git worktree add /tmp/wbt-rollback <要退回的 tag>
cd /tmp/wbt-rollback && railway link && railway up
```

部署完讀 `wayneblacktea://system/build-info` 確認版號(`railway up` 沒有 commit 資訊,`commit` 會是 `none`),log 要有 `auto-migrate disabled via WBT_AUTO_MIGRATE`。新版的表與資料原封不動留著,舊版不會去讀。

再升回新版之前 MUST 先 `railway variable set 'WBT_AUTO_MIGRATE=true' --skip-deploys`:沒改回來,之後每一版的新 migration 都不會跑,而且啟動時不會報錯。NEVER 用 `railway variable delete`:它沒有 `--skip-deploys`,會先讓舊版在沒有這個變數的狀態下重新部署。

**這個做法只在新版的 migration 全是「新增」時成立**(加表、加索引、放寬檢查)。有刪欄位、改欄位型別或改寫資料的 migration,退版前要先決定怎麼還原資料。3.0(migration 93 起)全是新增;2.6.238 與 3.0 之間來回走過一遍,兩版寫入的資料都在。

## Aiven PostgreSQL — 本機連線

`.env.local` 有兩個必要 env:`DATABASE_URL`(含 `?sslmode=require`)與 `PGSSLROOTCERT`(指向 repo 根的 `ca.pem`)。**MUST 同時帶 `PGSSLROOTCERT`**,否則 SSL certificate verify failed:

```bash
PGSSLROOTCERT=$(grep '^PGSSLROOTCERT=' .env.local | cut -d= -f2-) \
  psql "$(grep '^DATABASE_URL=' .env.local | cut -d= -f2-)" -c "SELECT 1"
```

**不可用**(三種都實測過):

- `PGSSLROOTCERT=""` —— 空值仍驗 cert
- `sslmode=no-verify` —— 這台機器的 psql 版本不認識這個值
- 不帶 `PGSSLROOTCERT` 直接 `psql "$DATABASE_URL"` —— certificate verify failed

**本機沒裝 psql 時**(`psql not found`)走 Docker client,`ca.pem` mount 進去、連線字串走 env 不外露:

```bash
DB=$(grep '^DATABASE_URL=' .env.local | cut -d= -f2-)
docker run --rm -v "$PWD/ca.pem:/ca.pem:ro" -e PGSSLROOTCERT=/ca.pem -e PGCONN="$DB" -e SQL="<your SQL>" \
  postgres:16-alpine sh -c 'psql "$PGCONN" -P pager=off -c "$SQL"'
```

這個 DB = dashboard 與 MCP 寫入的**同一個 production DB**(驗法:`SELECT` 某筆剛用 MCP 改過的 task,status 一致即同庫)。MCP 的 `list_tasks` 預設只回未結單,已結的(completed / cancelled)只能這樣直查或直改。

⚠ **這條路在某些網路上完全不通** —— Aiven 的連接埠會跟 SSH port 22 一起被擋掉。先分流再決定走不走:

```bash
nc -z -G 15 <aiven-host> <port>; echo "RC=$?"      # RC=1 → 被擋,psql 這條路放棄
```

被擋時的替代路徑有兩條:production 自己的 HTTP API(`GET /api/tasks?status=all`,帶 `X-API-Key`),或 Aiven 主控台的 query editor。

## 外部監控:LLM 狀態端點

給外部 uptime 監控輪詢「LLM 還活著嗎」。其他三個通道(Discord 推播、啟動時探測模型清單、dashboard 橫幅)見各自程式;這一條是唯一不需要任何金鑰的讀法。

**端點**:`GET /health/llm-status`(同路徑也接受 `HEAD`,只回狀態碼、不回 body)。

- **不需認證**:不帶 `X-API-Key`、不需要自訂 header。細節(provider、model、計數)仍只在認證後的 `/api/health/llm`。
- **回應**:`{"status":"ok|impaired|down"}`,body 只有這一個鍵,不含 provider 或 model 名稱。
- **狀態碼**:`200` = `ok` 或 `impaired`(有 fallback 在撐);`503` = `down`。`down` 包含三種情況:所有 provider 都持續失敗、**剛重啟尚未有任何成功呼叫**(unknown)、以及沒有設定任何 provider。
- **限流**:每個 IP 每秒 1 次,超過回 `429`。
- **重啟後的雜訊**:程序重啟後到第一次 LLM 成功呼叫前會是 `503`(`classifyLLM` 的既有設計:沒有證據不當作健康)。呼叫可能相隔很久,這段時間的 `down` 不代表故障。
- 監控服務只要能依 HTTP 狀態碼判 up/down 即可。

### UptimeRobot 免費版設定步驟

帳號由 user 自行開立(不在 repo 內)。

1. 登入 UptimeRobot,新增 monitor,類型選 **HTTP(s)**。
2. URL 填 `https://<正式網域>/health/llm-status`(`<正式網域>` 取自 `railway variables --json | jq -r '.RAILWAY_PUBLIC_DOMAIN'`;不要在 URL 或 header 放任何金鑰)。
3. 不設任何 header。
4. 方法選 GET(若有選項);沒有選項就用預設即可,端點同時支援 GET 與 HEAD。免費版 monitor 送 HEAD 或 GET 一律**未驗證**,以官網為準。
5. 以狀態碼判斷:`200` = up,`503` = down。
6. 通知管道(email / Discord / 其他)由 user 在 UptimeRobot 自行設定。

**免費版的檢查間隔與通知管道上限:未驗證,以官網 https://uptimerobot.com/pricing 為準。** 本文不寫出具體間隔或數量。

驗證本機行為(剛啟動、尚無成功呼叫時預期 503):

```bash
curl -s -w ' %{http_code}\n' localhost:<PORT>/health/llm-status
# 預期:{"status":"down"} 503
```
