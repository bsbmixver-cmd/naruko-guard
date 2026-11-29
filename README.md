# Naruko Guard (鳴子Guard)

バックアップ用外付けHDDを自動制御するセキュリティツール。囮ファイル監視ツール「鳴子（Canary）」と連携し、異常検知時に全ディスクを緊急アンマウントしてデータを守ります。

---

## 概要 / Overview

```
                        state-*.json
  [鳴子 (Canary)]  ───────────────────>  [鳴子Guard]
   囮ファイルを監視                        状態ファイルを監視
   異常があればalert                       |
                                          +-- 異常検知 → 全ディスク緊急アンマウント
                                          +-- スケジュールでマウント/アンマウント
                                          +-- メール/Discord通知
                                          +-- CLI / REST APIでディスク操作
```

鳴子（Canary）はネットワーク上の各ホストで囮ファイルのハッシュを監視し、改ざん・削除を検知します。鳴子Guardはその状態ファイル (`state-*.json`) をfsnotifyでリアルタイム監視し、異常を検知した瞬間に全外付けディスクをアンマウントします。

ランサムウェアなどがバックアップディスクを暗号化する前に、物理的に切り離すことが目的です。

## 特徴 / Features

- **緊急アンマウント** -- Canaryのアラート検知で全ディスクを即座にアンマウント
- **I/O完了待ち** -- アンマウント前にディスクI/Oの完了を待機（タイムアウト付き）
- **スケジュール制御** -- 曜日・時刻指定でマウント/アンマウントを自動化
- **マウント拒否** -- アラート中はマウント操作を自動拒否
- **メール通知（デフォルト）** -- SMTP経由でイベントをメール通知（レート制限付き）
- **Discord通知（オプション）** -- Discord Webhookでの通知も可能
- **複数ホスト対応** -- 複数のCanaryホストの状態を集約監視
- **Web UI** -- ブラウザでダッシュボード表示・操作可能（CLIなしでも使える）
- **REST API + CLI** -- デーモンにAPIサーバーを内蔵。CLIはAPIクライアントとして動作
- **Wazuh連携** -- アラートをWazuh形式で出力可能（SIEM連携）
- **Go単一バイナリ** -- 依存なし。macOS / Linux / Windows対応
- **MIT License** -- 無料・オープンソース

## クイックスタート / Quick Start

### 1. ビルド

```bash
git clone https://github.com/bsbmixver-cmd/naruko-guard.git
cd naruko-guard
go build -o naruko-guard ./cmd/naruko-guard/
```

バージョンを埋め込む場合:

```bash
go build -ldflags "-X main.version=1.0.0" -o naruko-guard ./cmd/naruko-guard/
```

### 2. 設定ファイルを配置

```bash
sudo mkdir -p /etc/naruko-guard
sudo cp config/mac-config.toml /etc/naruko-guard/config.toml
sudo vim /etc/naruko-guard/config.toml  # 環境に合わせて編集
```

### 3. ログディレクトリを作成

```bash
sudo mkdir -p /var/log/naruko-guard
```

### 4. デーモン起動

```bash
sudo ./naruko-guard -config /etc/naruko-guard/config.toml
```

### 5. 動作確認

```bash
# 別のターミナルから
./naruko-guard status
./naruko-guard disks
```

## 設定ファイルリファレンス / Configuration Reference

設定ファイルはTOML形式です。

```toml
# --- 全般設定 ---
[general]
log_file  = "/var/log/naruko-guard/guard.log"   # ログ出力先
log_level = "info"                               # ログレベル: debug, info, warn, error

# --- API サーバー ---
[api]
listen = "127.0.0.1:19840"   # APIリッスンアドレス
token  = "CHANGE-ME"         # Bearer認証トークン（必須）

# --- Canary監視 ---
[canary]
enabled             = true                       # Canary監視の有効/無効
state_dir           = "/var/log/naruko-guard"    # state-*.json の格納ディレクトリ
stale_threshold_sec = 600                        # この秒数更新がなければstale判定（デフォルト: 600）

# --- メール通知（デフォルト） ---
[email]
enabled        = true
smtp_host      = "smtp.gmail.com"
smtp_port      = 587
username       = "your-email@gmail.com"
password       = "your-app-password"
from           = "naruko-guard@example.com"
to             = ["admin@example.com"]
rate_limit_sec = 60    # 同種イベントの通知間隔（秒）

# --- Discord通知（オプション） ---
[discord]
enabled        = false   # 使う場合は true にして webhook_url を設定
webhook_url    = ""
rate_limit_sec = 60

# --- Wazuh連携（オプション） ---
[wazuh]
enabled    = false    # Wazuhアラート出力の有効/無効
log_format = "json"   # 出力形式

# --- ディスク定義（1台以上必須） ---
# serial または volume_uuid のいずれかを指定
[[disk]]
volume_uuid = "EBD0060A-DE41-46C5-8FFF-EC35FF3DBBA6"   # macOSのボリュームUUID
name        = "mac_exp"                                   # 表示名

[[disk]]
serial = "USB DISK 3.0"   # diskutilのシリアル番号
name   = "TestUSB"

# --- スケジュール（オプション・複数定義可） ---
[[schedule]]
disk       = "mac_exp"    # 対象ディスクのserial/volume_uuid
mount_at   = "08:00"      # マウント時刻 (HH:MM)
unmount_at = "23:00"      # アンマウント時刻 (HH:MM)
weekdays   = [1,2,3,4,5]  # 実行曜日（0=日, 1=月, ..., 6=土）

# --- I/Oガード ---
[io_guard]
timeout_sec       = 300   # I/O完了待ちのタイムアウト（秒）
poll_interval_sec = 10    # I/O状態のポーリング間隔（秒）
```

### ディスクの識別方法

| OS | 推奨 | 確認方法 |
|---|---|---|
| macOS | `volume_uuid` | `diskutil info /Volumes/ディスク名 \| grep "Volume UUID"` |
| Linux | `serial` | `lsblk -o NAME,SERIAL` または `udevadm info --query=property --name=/dev/sdX` |
| Windows | `serial` | `wmic diskdrive get serialnumber` |

## CLIコマンド一覧 / CLI Commands

CLIはデーモンのREST APIに接続して動作します。デーモンが起動している必要があります。

```
naruko-guard [command] [options]
```

| コマンド | 説明 | 使用例 |
|---|---|---|
| (引数なし) | デーモンモードで起動 | `naruko-guard -config /etc/naruko-guard/config.toml` |
| `mount <serial>` | 指定ディスクをマウント | `naruko-guard mount mac_exp` |
| `unmount <serial>` | 指定ディスクをアンマウント（I/O完了待ち付き） | `naruko-guard unmount mac_exp` |
| `status` | 全体ステータスをJSON出力 | `naruko-guard status` |
| `status <serial>` | 特定ディスクのステータスをJSON出力 | `naruko-guard status mac_exp` |
| `disks` | 登録ディスク一覧を表示 | `naruko-guard disks` |
| `reset-alert` | Canaryアラート状態をリセット | `naruko-guard reset-alert` |
| `version` | バージョンを表示 | `naruko-guard version` |

### 設定ファイルの指定

CLIコマンドでもデーモンと同じ設定ファイルを読み込みます（APIアドレスとトークンの解決に使用）。デフォルトは `/etc/naruko-guard/config.toml` です。

```bash
naruko-guard status --config /path/to/config.toml
```

### ステータス出力例

```json
{
  "canary": "ok",
  "disks": [
    {
      "serial": "EBD0060A-DE41-46C5-8FFF-EC35FF3DBBA6",
      "name": "mac_exp",
      "mounted": true,
      "last_mount": "2026-11-29T08:00:00+09:00",
      "last_unmount": "2026-11-28T23:00:00+09:00"
    }
  ]
}
```

## Web UI

デーモン起動後、ブラウザで `http://127.0.0.1:19840/` にアクセスするとダッシュボードが表示されます。

- Canary状態の確認
- ディスクのマウント状態確認
- マウント/アンマウントボタンによる操作
- アラートリセット
- 5秒間隔で自動更新

CLIを使わなくても、ブラウザだけで全ての操作が可能です。

## 自動起動 / Auto Start

### macOS (launchd)

リポジトリに同梱の plist を使用します。

```bash
# バイナリを配置
sudo cp naruko-guard /usr/local/bin/

# plistを配置
sudo cp launchd/com.mizutani.naruko-guard.plist /Library/LaunchDaemons/

# 起動
sudo launchctl load /Library/LaunchDaemons/com.mizutani.naruko-guard.plist

# 停止
sudo launchctl unload /Library/LaunchDaemons/com.mizutani.naruko-guard.plist

# ログ確認
tail -f /var/log/naruko-guard/guard.log
```

plistの内容:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>com.mizutani.naruko-guard</string>
    <key>ProgramArguments</key>
    <array>
        <string>/usr/local/bin/naruko-guard</string>
        <string>-config</string>
        <string>/etc/naruko-guard/config.toml</string>
    </array>
    <key>RunAtLoad</key>
    <true/>
    <key>KeepAlive</key>
    <true/>
    <key>StandardOutPath</key>
    <string>/var/log/naruko-guard/stdout.log</string>
    <key>StandardErrorPath</key>
    <string>/var/log/naruko-guard/stderr.log</string>
    <key>UserName</key>
    <string>root</string>
</dict>
</plist>
```

### Linux (systemd)

```ini
# /etc/systemd/system/naruko-guard.service
[Unit]
Description=Naruko Guard - Backup Disk Security Controller
After=network.target

[Service]
Type=simple
ExecStart=/usr/local/bin/naruko-guard -config /etc/naruko-guard/config.toml
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```bash
sudo systemctl daemon-reload
sudo systemctl enable --now naruko-guard
sudo systemctl status naruko-guard
```

## 鳴子（Canary）との連携 / Canary Integration

鳴子Guardは単体でもスケジュール制御ツールとして使えますが、鳴子（Canary）と組み合わせることで異常検知による自動防御が有効になります。

### 連携の仕組み

1. 鳴子（Canary）が各ホストで囮ファイル（デコイ）を定期的にハッシュチェック
2. 結果を `state-<hostname>.json` として `canary.state_dir` に書き出す
3. 鳴子Guardが fsnotify でファイル変更をリアルタイム検知
4. 以下のいずれかで **Alert** に遷移:
   - 鳴子が `"status": "alert"` を報告した場合（Canary側の自己申告）
   - 鳴子Guardが前回と今回のハッシュを比較し、差異を検出した場合（Guard側の独立検証）
   - 囮ファイルが削除された場合
5. Alert遷移と同時に:
   - マウント中の全ディスクを緊急アンマウント
   - メール（およびDiscord有効時はDiscord）へ緊急通知を送信
   - 以降のマウント操作を拒否
6. `reset-alert` コマンドで手動解除するまでAlert状態が維持される

### Canaryのステータス

| ステータス | 意味 | Guardの動作 |
|---|---|---|
| `ok` | 正常 | 通常運用 |
| `alert` | 異常検知 | 全ディスク緊急アンマウント、マウント拒否 |
| `stale` | Canaryからの応答なし（`stale_threshold_sec` 超過） | 警告通知。マウントは許可（警告付き） |
| `down` | Canaryプロセス未検出 | 警告通知。マウントは許可（警告付き） |
| `disabled` | Canary監視無効 | 監視なしで運用 |

### 複数ホスト監視

`canary.state_dir` に複数のホストの状態ファイルを配置できます。リモートホストからは rsync, scp, NFS等で同期してください。いずれか1台でも Alert を報告すれば、Guard全体が Alert に遷移します。

```
/var/log/naruko-guard/
  state-liva-ubuntu.json    <- ホスト1 (Ubuntu)
  state-sena-mac.json       <- ホスト2 (macOS)
  state-fileserver.json     <- ホスト3 (ファイルサーバー)
```

## ライセンス / License

MIT License

Copyright (c) mizutani-kikaku

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
