[English](./README.md) | 繁體中文

# mc-dev-serve

**面向 Minecraft 伺服器核心與插件自動化開發的單容器多測試服沙盒、常駐控制面、CLI 與 MCP 伺服器，內建雙服差分驗證與壓測能力。**

`mc-dev-serve` 是 `smile-minecraft` 四核心 AI Agent 自動化開發聯盟的「自動化測試機房與監控台」，與 [mc-spec](https://github.com/smile-minecraft/mc-spec)、[mc-asset](https://github.com/smile-minecraft/mc-asset) 及 [BloodCraft](https://github.com/smile-minecraft/BloodCraft) 透過 CLI 與 MCP 協作。

> **專案狀態**：初期架構骨架（`v0.0.1-dev`）。核心規格與分階段實施計畫已建立，正依序推進單容器 MVP、雙服差分與壓測規模化實作。

## 核心架構特色

- **單一多架構容器、零預烘焙核心**：僅維護 1 個支援 `linux/amd64` 與 `linux/arm64` 的通用輕量 Docker 映像（極簡 Linux + 精簡 JRE 21 + `mc-dev-serve` Go Daemon），不預先打包任何 Minecraft 伺服器核心檔案。
- **按需下載與共享快取卷（`/cache`）**：自動從 Mojang Piston Meta（Vanilla）、PaperMC Fill API（Paper / Folia / Velocity）、Purpur API、GitHub Releases（依架構抓 PumpkinMC）與 Adoptium API（多版本 Temurin JRE）按需抓取並透過 Hardlink / Symlink 複用。
- **容器內多進程隔離與 `tmpfs` 極速重置**：在單一容器內的 `--tmpfs /work/<instance_id>/` 並行運行多個核心實例（如 Paper `25565`、Folia `25566`、PumpkinMC `25567`），避開 macOS bind mount 寫入瓶頸，實作低於 0.5 秒的乾淨快照重置。
- **Go 單一靜態執行檔（`CGO_ENABLED=0`）**：同一支執行檔兼任宿主機 Thin CLI、stdio MCP 伺服器（`mc-dev-serve mcp`）與容器內 Daemon（`:7777`）。
- **統一控制介面、日誌結構化診斷與資源包託管**：自動適配 `stdin`、`RCON` 與 PumpkinMC MSMP WebSocket，支援 `/tick freeze`、`/tick step` 等確定性測試原語；結構化解析 Gradle / Maven / Cargo 編譯錯誤與 Java Stacktrace / Rust Panic / Watchdog 報告；內建輕量 HTTP 伺服器託管 `mc-asset` 產出的資源包並自動注入 `server.properties`（含 SHA-1）。
- **同容器雙服差分與多假人壓測**：透過 `diff` 同步驅動兩組 BloodCraft 比對參考服與待測核心的行為及封包差異；透過 `bench` 整合 Spark / JVM JFR 輸出 MSPT（P50/P95/P99）、記憶體趨勢與 Folia 跨執行緒例外摘要。

## 規劃容器啟動方式

```bash
docker run -d --name mc-dev-serve \
  -p 7777:7777 \
  -p 25565-25585:25565-25585 \
  -v mc-cache:/cache \
  --tmpfs /work \
  smile-minecraft/mc-dev-serve
```

## 規劃 CLI 與 MCP 工具面

所有 CLI 指令皆支援人類可讀輸出與 `--json` 結構化模式，並透過 `mc-dev-serve mcp`（stdio）以相同底層邏輯提供給 AI Agent：

| CLI 指令 | MCP Tool | 功能說明 |
| --- | --- | --- |
| `mc-dev-serve start` | `dev_serve_start` | 按需下載核心與 JRE、分配可用埠口並啟動實例（`--core`、`--version`、`--plugin`、`--world`、`--pack`） |
| `mc-dev-serve list` | `dev_serve_list` | 列出容器內運行中實例的核心、版本、埠口、CPU/RAM 與狀態 |
| `mc-dev-serve deploy` | `dev_serve_deploy` | 上傳並部署插件或核心產物，執行熱重載或快速增量重啟 |
| `mc-dev-serve exec` | `dev_serve_exec` | 依核心自動走 stdin / RCON / MSMP 執行指令並回傳結果 |
| `mc-dev-serve logs` | `dev_serve_logs` | 回傳壓縮過濾後的編譯錯誤、Stacktrace / Panic 與對應檔案行號 |
| `mc-dev-serve reset` | `dev_serve_reset` | 於 `tmpfs` 內秒級重置世界存檔與插件資料至乾淨快照 |
| `mc-dev-serve diff` | `dev_serve_diff` | 驅動 BloodCraft 執行同容器雙服差分並回傳差異清單與 Pass/Fail |
| `mc-dev-serve bench` | `dev_serve_bench` | 獨佔執行多假人壓測並回傳 MSPT 分佈、記憶體與熱點函式 |

## 生態系成員

- **[mc-spec](https://github.com/smile-minecraft/mc-spec)**：Go + 純 Go SQLite FTS5 離線唯讀 Minecraft 全方位知識引擎。
- **[mc-asset](https://github.com/smile-minecraft/mc-asset)**：Minecraft 像素材質、3D 模型、動態貼圖與資源包工具鏈（含強型別常數生成與 SHA-1 清單）。
- **[BloodCraft](https://github.com/smile-minecraft/BloodCraft)**：零 GC 無頭 Minecraft 協定客戶端機器人（CLI / C-ABI / Python SDK / MCP）。

## 開發指令

```bash
go test -race ./...
go build ./cmd/mc-dev-serve
```

## 授權條款

[MIT](./LICENSE)
