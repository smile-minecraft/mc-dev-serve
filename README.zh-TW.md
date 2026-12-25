[English](./README.md) | 繁體中文

# mc-dev-serve

**Minecraft 伺服器與插件全自動開發的一體化 Docker 沙盒、多伺服器 Daemon、CLI 與 MCP 伺服器，涵蓋雙服 Parity 差分與多假人壓測。**

`mc-dev-serve` 是 `smile-minecraft` 四核心 AI Agent 自動化開發聯盟的「自動化測試機房與監控台」，與 [mc-spec](https://github.com/smile-minecraft/mc-spec)、[mc-asset](https://github.com/smile-minecraft/mc-asset)、[BloodCraft](https://github.com/smile-minecraft/BloodCraft) 併肩運作。

> **專案狀態**：三個 Phase 均已實作完成——隔離多實例生命週期、同容器雙服 Parity 差分、整合 Spark/JFR 的獨佔壓測，以及資源包託管。`go test -race ./...` 端對端覆蓋所有對外介面。

## 架構重點

- **單一多架構容器、零預烘焙核心**：一份輕量 `linux/amd64` + `linux/arm64` Docker 映像，內含精簡 Linux 基底、Temurin 21 JRE 與 `mc-dev-serve` Go Daemon。映像不預先烘焙任何 Minecraft 伺服器 jar。
- **隨選下載與共享快取（`/cache`）**：自動向 Mojang Piston Meta（Vanilla）、PaperMC Fill API（Paper、Folia、Velocity）、Purpur API 與 GitHub Releases（架構感知的 PumpkinMC 執行檔）抓取官方建置，並可自 Adoptium API 取得其他 Temurin JRE 版本。實例之間以硬連結重用快取產物。
- **`tmpfs` 上的多實例隔離**：同一容器可同時運行多個核心，各自位於 `/work/<instance_id>/`（掛載於 `--tmpfs`）。每個實例都由同一組配置器取得專屬的遊戲埠口（25565-25585）與 RCON 埠口（25575-25595），擁有強制執行的記憶體／CPU 配額，以及自己的確定性測試世界（固定種子、關閉生物生成與天氣循環）。
- **單一靜態 Go 執行檔（`CGO_ENABLED=0`）**：同一份執行檔同時是主機端薄 CLI、stdio MCP 伺服器（`mc-dev-serve mcp`）與容器內 Daemon（`daemon`，`:7777`）。CLI 與 MCP 伺服器呼叫同一層操作邏輯，`--json` 輸出與 MCP 工具結果不可能互相漂移。
- **極速快照回復**：首次啟動時擷取乾淨世界快照；`reset` 就地還原（`< 0.5s`）並讓實例回到原本的埠口繼續運行。
- **統一控制介面與結構化診斷**：自動適配 `stdin`、RCON 與 PumpkinMC MSMP WebSocket，並提供 `/tick freeze`、`/tick step` 等確定性測試原語。`logs` 回傳排序後的 Top-N 診斷而非原始日誌：`gradle-compile`、`maven-compile`、`cargo-compile`、`java-stacktrace`、`rust-panic` 與 `watchdog`，每筆都附檔名、行號與出現次數。
- **資源包託管**：`--pack` 接受 `mc-asset` 的 `manifest.json` 或單純的 `.zip`。Daemon 會驗證 SHA-1、於 `/packs/<instance-id>/<sha1>.zip` 託管，並把 `resource-pack` 與 `resource-pack-sha1` 寫入 `server.properties`。
- **同容器雙服差分與多假人壓測**：`diff` 同時驅動 BloodCraft 對參考服與待測服執行同一劇本並回傳排序後的 Top-N 差異；`bench` 執行獨佔的多假人壓測並整合 Spark / JVM JFR 剖析。

## 容器啟動

```bash
docker buildx build --platform linux/amd64,linux/arm64 -t smile-minecraft/mc-dev-serve .

docker run -d --name mc-dev-serve \
  -p 7777:7777 \
  -p 25565-25585:25565-25585 \
  -v mc-cache:/cache \
  --tmpfs /work \
  smile-minecraft/mc-dev-serve
```

映像的 entrypoint 就是 Daemon 本身：
`mc-dev-serve daemon --addr :7777 --cache-dir /cache --work-dir /work`，
並內建呼叫 `mc-dev-serve health --daemon-url http://127.0.0.1:7777` 的 `HEALTHCHECK`。

## CLI 指令對照表

所有指令都接受 `--daemon-url`（環境變數 `MC_DEV_SERVE_URL`）與 `--json`。加上
`--json` 時，stdout 會輸出與對應 MCP 工具完全相同的結構化文件；錯誤一律走 stderr。

| CLI 指令 | MCP 工具 | 說明 |
| --- | --- | --- |
| `mc-dev-serve start` | `dev_serve_start` | 隨選下載核心與 JRE、配置埠口並啟動隔離實例（`--core`、`--version`、`--build`、`--id`、`--port`、`--memory`、`--cpus`、`--seed`、`--pack`、可重複的 `--plugin`） |
| `mc-dev-serve list` | `dev_serve_list` | 列出實例的核心、狀態、埠口、目錄、配額與託管資源包 |
| `mc-dev-serve deploy` | `dev_serve_deploy` | 上傳並安裝產物（`--file`、`--kind plugin\|core\|pack`、`--strategy reload\|restart`、`--reload-command`） |
| `mc-dev-serve exec` | `dev_serve_exec` | 執行單一控制台指令（`--transport auto\|stdin\|rcon\|msmp`、`--timeout 10s`） |
| `mc-dev-serve logs` | `dev_serve_logs` | 回傳實例日誌的排序 Top-N 診斷（`--since`、`--limit`、`--tail`） |
| `mc-dev-serve reset` | `dev_serve_reset` | 在 `< 0.5s` 內還原乾淨世界快照並重新啟動實例 |
| `mc-dev-serve diff` | `dev_serve_diff` | 依 Parity 劇本差分參考服與待測服（`--oracle`、`--target`、`--scenario`、`--all-builtins`、`--top`、`--out`、`--bloodcraft-bin`） |
| `mc-dev-serve bench` | `dev_serve_bench` | 獨佔多假人壓測（`--bots`、`--scenario`、`--duration`、`--profiler auto\|spark\|jfr\|none`、`--allow-shared`、`--top`、`--out`、`--bloodcraft-bin`） |
| `mc-dev-serve stop` | — | 優雅停止單一實例 |
| `mc-dev-serve daemon` | — | 啟動容器內 Daemon（`--addr`、`--cache-dir`、`--work-dir`） |
| `mc-dev-serve health` / `status` | — | 查詢 `/healthz` |
| `mc-dev-serve mcp` | — | 啟動含 8 個 `dev_serve_*` 工具的 MCP stdio 伺服器 |
| `mc-dev-serve version` / `help` | — | 輸出版本或使用說明 |

範例：

```bash
mc-dev-serve start --core paper --memory 1024 --cpus 2 --plugin build/BloodCraft.jar
mc-dev-serve start --core paper --pack build/pack/manifest.json
mc-dev-serve list --json
mc-dev-serve deploy paper-1 --file build/BloodCraft.jar --strategy reload
mc-dev-serve deploy paper-1 --kind pack --file build/pack/manifest.json
mc-dev-serve exec paper-1 -- "tick freeze"
mc-dev-serve logs paper-1 --limit 3
mc-dev-serve diff paper-1 pumpkin-1 --scenario movement-zero-pullback
mc-dev-serve diff paper-1 pumpkin-1 --all-builtins --top 5 --out /tmp/diff
mc-dev-serve bench paper-1 --bots 10 --scenario idle-load --duration 30s
mc-dev-serve bench paper-1 --profiler jfr --allow-shared --top 5 --out /tmp/bench
mc-dev-serve reset paper-1
```

支援的核心：`vanilla`、`paper`、`folia`、`velocity`、`purpur`、`pumpkin`。

## MCP 工具

`mc-dev-serve mcp` 以 stdio 提供 MCP 協定並掛載八個工具，每個工具回傳的結構化內容
與對應 CLI 指令加上 `--json` 的輸出完全一致。

| 工具 | 參數 | 回傳 |
| --- | --- | --- |
| `dev_serve_start` | `core`、`id`、`version`、`build`、`port`、`memoryMb`、`cpus`、`seed`、`pack`、`plugins` | 實例摘要與已部署的插件清單 |
| `dev_serve_list` | — | 所有實例的狀態、埠口與資源包 |
| `dev_serve_deploy` | `instance`、`file`、`filename`、`kind`、`strategy`、`command` | 部署摘要（路徑、位元組數、SHA-256/SHA-1、是否 reload／restart） |
| `dev_serve_exec` | `instance`、`command`、`transport`、`timeout` | 擷取的輸出、傳輸方式與耗時 |
| `dev_serve_logs` | `instance`、`since`、`limit`、`tail` | 排序診斷、分類計數、雜訊行數與原始日誌路徑 |
| `dev_serve_reset` | `instance` | 還原耗時、還原時間戳與實例狀態 |
| `dev_serve_diff` | `oracle`、`target`、`scenario`、`allBuiltins`、`top`、`out`、`bloodcraftBin` | 判定結果、分類計數、Top-N 差異、量測數據與報告／追蹤檔路徑 |
| `dev_serve_bench` | `instance`、`bots`、`scenario`、`duration`、`profiler`、`allowShared`、`top`、`out`、`bloodcraftBin` | MSPT 百分位、記憶體趨勢、Top-N 熱點、Folia 例外與報告路徑 |

## 環境變數

| 環境變數 | 預設值 | 用途 |
| --- | --- | --- |
| `MC_DEV_SERVE_URL` | — | 所有 CLI 指令連線的 Daemon 位址 |
| `MC_DEV_SERVE_ADDR` | `:7777` | Daemon 監聽位址 |
| `MC_DEV_SERVE_CACHE_DIR` | `/cache` | 共享產物快取目錄 |
| `MC_DEV_SERVE_WORK_DIR` | `/work` | 暫時性實例工作目錄 |
| `BLOODCRAFT_BIN` | `bloodcraft` | `diff` 與 `bench` 驅動的 BloodCraft CLI |

## 五個內建 Vanilla Parity 劇本

`diff` 內建五個宣告式劇本，全部使用 CLI 接受的同一套劇本語言撰寫，因此內建劇本
不可能與自訂檔案產生語法漂移：

| 劇本 | 比對內容 |
| --- | --- |
| `movement-zero-pullback` | 玩家移動、座標與伺服器拉回次數 |
| `block-place-break` | 方塊放置與破壞後的狀態 |
| `redstone-piston-pulse` | 紅石訊號與活塞伸出／收回 |
| `fluid-water-flow` | 水源放置與水流擴散範圍 |
| `inventory-container-sync` | 背包點擊與容器內容同步 |

`--scenario` 也接受 `builtin:<name>` 或自訂 YAML／JSON 劇本檔路徑。報告包含
`verdict`（`pass`／`fail`）、各分類 `counts`（`blocks`、`entities`、`pullbacks`、
`packets`、`conditions`）、`topDiffs`、`metrics`，以及完整報告與雙方封包追蹤檔的
路徑；`--out` 會保留這些檔案。

## 資源包託管

`start --pack` 與 `deploy --kind pack` 接受 `mc-asset` 的 `manifest.json` 或單純的
`.zip`：

```json
{
  "name": "BloodCraft Pack",
  "version": "1.0.0",
  "format": "zip",
  "zip": "mc-asset-1.0.0.zip",
  "sha1": "<封存檔的 40 碼十六進位 SHA-1>",
  "size": 12345
}
```

Daemon 會驗證 SHA-1，於 `GET /packs/<instance-id>/<sha1>.zip` 提供下載（支援
`ETag`、`Content-Type: application/zip` 與 `HEAD`），並把 `resource-pack` 與
`resource-pack-sha1` 寫入該實例的 `server.properties`。被竄改的封存檔會以
`ErrSHA1Mismatch` 拒絕；刪除實例後即刻停止託管其資源包。

## 獨佔壓測

只要容器內還有其他實例在運行，`bench` 就會拒絕執行，而 Daemon 的鎖也會拒絕第二個
並行壓測。`--allow-shared` 允許與其他實例並跑，但回報 `benchmarkValid: false`：那是
煙霧測試，永遠不是有效基線。結果包含 MSPT P50/P95/P99、記憶體趨勢、Top-N Spark 或
JFR 熱點（`--profiler auto|spark|jfr|none`）、Folia 跨執行緒例外，以及完整 JSON 報告
的路徑。

## 單容器多 Worktree 並行

一台 Daemon 可同時服務多個 `git worktree` 工作區。
`tests/phase3_worktree_parallel_test.go` 會讓三個工作區（`wt-1`、`wt-2`、`wt-3`）
以不同核心並發啟動，並斷言它們取得完全不重疊的遊戲埠口與 RCON 埠口、彼此隔離的
目錄與世界、各自的資源包 URL 與 `server.properties` 鍵值，以及各自部署的插件 jar；
同時斷言對 `wt-1` 執行 `reset` 後，`wt-2` 與 `wt-3` 仍在原本的埠口與 PID 上運行且
世界檔案分毫未動。

## Agent Skills

`skills/` 下有兩套標準 Agent Skills 收錄完整端對端工作流，並都以強制的人工真機
驗證與 AI 揭露簽核閘道作結：

- [`skills/plugin-dev-pipeline/SKILL.md`](./skills/plugin-dev-pipeline/SKILL.md)：
  mc-spec → git worktree → mc-asset → `start --pack` → 編譯／部署／驗證／logs／reset →
  獨佔 `bench` → 上架簽核閘道（Modrinth／Hangar／SpigotMC）。
- [`skills/core-parity-fix-pipeline/SKILL.md`](./skills/core-parity-fix-pipeline/SKILL.md)：
  mc-spec → git worktree → Oracle／Target 雙實例 → 內建劇本 `diff` →
  修正並回歸驗證至 `verdict: "pass"` → 對外開源核心 PR 簽核閘道。

## 生態系

- **[mc-spec](https://github.com/smile-minecraft/mc-spec)**：Go + 純 Go SQLite FTS5 離線唯讀 Minecraft 全方位知識引擎。
- **[mc-asset](https://github.com/smile-minecraft/mc-asset)**：Minecraft 像素材質、3D 模型、動畫與資源包工具鏈（含強型別常數生成與 SHA-1 清單）。
- **[BloodCraft](https://github.com/smile-minecraft/BloodCraft)**：零 GC 無頭 Minecraft 協定客戶端機器人（CLI／C-ABI／Python SDK／MCP）。

## 開發

```bash
gofmt -l .
go vet ./...
go test -race ./...
go build ./...
```

`scripts/verify.sh` 依序執行上述四步；CI 另外執行交叉編譯矩陣（`darwin/arm64`、
`linux/amd64`、`linux/arm64`、`windows/amd64`，皆為 `CGO_ENABLED=0`）。

## 授權

[MIT](./LICENSE)
