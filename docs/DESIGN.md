# channel-probe 设计与接口约定

独立的 Claude 渠道探针服务：定时向配置里的每个「渠道 × 模型」发真实请求，记录结果、算可用率和首字耗时、失败时告警。**只记录和告警，不改动任何渠道。**

## 组成

一个 Go 程序，内置网页看板，数据存 SQLite（纯 Go 驱动，无 CGO）。

```
cmd/channel-probe     入口
internal/config       读 YAML 配置
internal/probe        五类探针 + Anthropic /v1/messages 流式客户端
internal/store        SQLite：最新状态、历次运行、每次请求
internal/scheduler    到期判断、并发执行、告警判定
internal/alert        钉钉机器人
internal/server       HTTP 接口 + 内置看板页面（web/ 目录 embed）
```

## 概念

- **渠道（channel）**：一个上游端点 = base_url + api_key。配置里的 `id` 是它的固定标识。
- **模型（model）**：配置里的 `name` 是汇总用的统一名字；`upstream` 是实际发给这个渠道的模型名（不填则同 `name`）。同一个模型挂在多个渠道上时，看板按 `name` 汇总。
- **探针类型（kind）**：`liveness` 连通、`stream` 流式首字和停顿、`authenticity` 模型真伪、`recall` 多轮记忆、`cache` 提示词缓存。
- **状态（status）**：`pass` / `fail` / `inconclusive`（无结论，例如模型拒答）。

## HTTP 接口

除 `/healthz` 和静态页面外，所有 `/api/*` 都要带 `Authorization: Bearer <令牌>`。
成功返回 `{"success": true, "data": ...}`，失败返回 `{"success": false, "message": "..."}`。时间都是 Unix 秒。

**令牌和权限**

令牌有两种来源：配置文件里的 `server.access_token`（始终是管理员），和管理员签发的令牌（以 `cp_` 开头）。权限分两档：

- `viewer`（只读）：`GET /api/me`、`GET /api/board`、`GET /api/runs`、`GET /api/runs/{id}`。
- `admin`（管理员）：以上全部，加上其余所有接口。

令牌缺失、不对、被吊销或已过期，一律返回 401，用同一句话，不区分是哪一种。只读令牌调管理员的接口返回 403。

### GET /api/me

```json
{"name": "办公室大屏", "role": "viewer", "root": false, "token_id": "tok_Xk3..."}
```

`root` 为 true 表示用的是配置文件里的令牌，这时 `name` 是 `config`、`token_id` 为空。页面用它决定显示哪些标签页。

### GET /api/tokens

```json
{"items": [{
  "id": "tok_Xk3...", "name": "办公室大屏", "role": "viewer", "hint": "cp_9fKd…x2Qa",
  "created_at": 1796200000, "created_by": "config", "expires_at": 0,
  "last_used_at": 1796227000, "revoked_at": 0,
  "state": "active", "current": false
}]}
```

- 新的在前，已吊销和已过期的也在里面。
- `hint` 是令牌的开头和结尾；令牌本身和它的哈希都不返回。
- `state`：`active`、`revoked`、`expired`。`current` 表示这是发起本次请求的令牌。
- `created_by` 是签发它的令牌的名称，`config` 表示配置文件里的令牌。
- `expires_at`、`last_used_at`、`revoked_at` 为 0 分别表示不过期、从未使用、未吊销。`last_used_at` 每分钟最多更新一次。

### POST /api/tokens

请求体 `{"name": "办公室大屏", "role": "viewer", "expires_at": 0}`。`name` 必填，最长 64 个字符；`expires_at` 是 Unix 秒，必须在将来，0 表示不过期。

回答 `{"token": "cp_...", "item": {...}}`。**`token` 是令牌本身，只在这里出现一次**；服务只存它的哈希。

### DELETE /api/tokens/{id}

吊销，立即生效，记录保留。重复吊销保留第一次的时间。不存在返回 404；吊销发起本次请求的令牌返回 409。

### GET /api/board?hours=24

`hours` 是统计窗口，1~168，默认 24。

```json
{
  "generated_at": 1796228100,
  "window_hours": 24,
  "kinds": ["liveness", "stream", "authenticity", "recall", "cache"],
  "off_kinds": ["recall"],
  "models": [
    {
      "model": "claude-sonnet-4-6",
      "status": "fail",
      "channels": 3,
      "passed": 2,
      "failed": 1,
      "inconclusive": 0,
      "pending": 0,
      "runs": 1440,
      "runs_passed": 1400,
      "first_text_p50_ms": 1200,
      "first_text_p95_ms": 3100,
      "output_speed": 118.4,
      "rows": [
        {
          "channel_id": "aws-main",
          "channel_name": "AWS 主账号",
          "model": "claude-sonnet-4-6",
          "upstream_model": "us.anthropic.claude-sonnet-4-6-v1:0",
          "status": "fail",
          "runs": 480,
          "runs_passed": 440,
          "first_text_p50_ms": 1300,
          "first_text_p95_ms": 3300,
          "output_speed": 110.2,
          "failed_kinds": ["stream"],
          "origin": "mixed",
          "origins": [
            {"origin": "bedrock", "runs": 470, "last_run_at": 1796228000},
            {"origin": "anthropic", "runs": 10, "last_run_at": 1796150000}
          ],
          "kinds": {
            "stream": {
              "status": "fail",
              "reason": "slow_first_token",
              "detail": "first text after 12000ms, limit 10000ms",
              "consecutive_failures": 3,
              "last_run_at": 1796228000,
              "last_pass_at": 1796220000,
              "last_run_id": "r_8f3c...",
              "first_token_ms": 900,
              "first_text_ms": 12000,
              "total_ms": 15000,
              "max_gap_ms": 400,
              "input_tokens": 24,
              "output_tokens": 180,
              "cache_read_tokens": 0,
              "cache_write_tokens": 0
            }
          }
        }
      ]
    }
  ]
}
```

说明：

- `models` 按「有失败的在前，其次无结论，再按模型名」排序；`rows` 按「失败在前，再按渠道 id」排序。
- 模型的 `status`：任一渠道 `fail` 即 `fail`；否则任一 `inconclusive` 即 `inconclusive`；否则 `pass`；一个结果都还没有是 `pending`。
- 渠道行的 `status`：该行任一类探针 `fail` 即 `fail`，以此类推。`failed_kinds` 是这一行状态为 `fail` 的探针类型。
- `channels` = 该模型的渠道行数；`passed` / `failed` / `inconclusive` / `pending` 是按行状态数出来的，四者之和等于 `channels`。
- `runs` / `runs_passed` 只统计窗口内 `liveness` 和 `stream` 两类（可用率 = runs_passed / runs，`runs` 为 0 时页面显示「—」）。无结论的运行不计入。
- 首字 P50/P95 和输出速度（token/秒）来自窗口内通过的 `stream` 运行；没有样本时为 0。
- `origins` 是窗口内每种来源应答了几次运行（五类探针都算），次数多的在前；`origin` 是这一行的来源：只有一种就是它，不止一种是 `mixed`，窗口内没有得到应答的运行是 `""`。来源的取值见文末「来源」。
- `kinds` 里没有某个 key 表示这一格还没有记录：该类型在 `off_kinds` 里就显示「未开启」，否则显示「不适用」（例如 `liveness` 每个渠道只在最便宜的一个模型上跑，`cache` 只在 `cache: true` 的渠道上跑）。

**按供应商分组：`suppliers`**

同一个回答里还有 `suppliers`，是同一批行换一个方向分组：每个渠道一项，下面是它提供的每个模型。供应商就是渠道——一个上游地址加它的密钥。

```json
"suppliers": [
  {
    "channel_id": "aws-main",
    "channel_name": "AWS 主账号",
    "status": "fail",
    "models": 3,
    "passed": 2,
    "failed": 1,
    "inconclusive": 0,
    "pending": 0,
    "runs": 1440,
    "runs_passed": 1400,
    "first_text_p50_ms": 1200,
    "first_text_p95_ms": 3100,
    "output_speed": 118.4,
    "rows": [ ... ]
  }
]
```

- `rows` 里的每一行和 `models[].rows` 里的行是同一种结构、同一份数据。
- `models` = 该渠道的模型行数；`passed` / `failed` / `inconclusive` / `pending` 四者之和等于 `models`。状态、可用率、首字 P50/P95 和输出速度的算法与按模型分组完全相同，只是范围换成这个渠道的所有行。
- 两种分组统计的是同一批行，所以各自的行数、通过数、未通过数加起来相等。
- `suppliers` 按「有失败的在前，其次无结论，再按渠道 id」排序；每个供应商下面的 `rows` 按「失败在前，再按模型名」排序。

### GET /api/runs/{id}

一次运行的详情。`id` 是运行 ID。不存在返回 404。

```json
{
  "run_id": "r_8f3c...",
  "run_at": 1796228000,
  "channel_id": "aws-main",
  "channel_name": "AWS 主账号",
  "model": "claude-sonnet-4-6",
  "upstream_model": "us.anthropic.claude-sonnet-4-6-v1:0",
  "kind": "stream",
  "status": "fail",
  "reason": "slow_first_token",
  "detail": "first text after 12000ms, limit 10000ms",
  "origin": "bedrock",
  "first_token_ms": 900, "first_text_ms": 12000, "total_ms": 15000, "max_gap_ms": 400,
  "input_tokens": 24, "output_tokens": 180, "cache_read_tokens": 0, "cache_write_tokens": 0,
  "checks": [
    {"name": "reply", "step": 1, "status": "pass", "expected": "status 200, text, stream ended", "actual": "status 200, text, stream ended"},
    {"name": "first_text", "step": 1, "status": "fail", "expected": "<= 10000 ms", "actual": "12000 ms"}
  ],
  "requests": [
    {
      "step": 1,
      "request_id": "q_51ab...",
      "upstream_request_id": "req_011C...",
      "status_code": 200,
      "error_message": "",
      "first_token_ms": 900, "first_text_ms": 12000, "total_ms": 15000, "max_gap_ms": 400,
      "input_tokens": 24, "output_tokens": 180, "cache_read_tokens": 0, "cache_write_tokens": 0,
      "request_body": "{...}",
      "response_body": "event: message_start\ndata: {...}\n\n..."
    }
  ]
}
```

`checks[].status` 可能是 `pass` / `fail` / `inconclusive` / `skipped`（这个渠道上不做这项检查）。请求体里不含密钥。`origin` 是这次运行的来源；一次运行里的几个请求来源不一致时是 `mixed`，没有请求得到应答时是 `""`。

### GET /api/runs?channel_id=&model=&kind=&status=&limit=50

最近的运行，新的在前，不带 `checks` 和 `requests`。筛选参数都可省略，`limit` 1~200。返回 `{"items": [...]}`，每项字段同上面运行详情的顶层字段。

### POST /api/probe

立即探测。请求体 `{"channel_id": "", "model": "", "kind": ""}`，三个字段都可省略（省略 = 不限）。立即返回 `{"queued": 12}`，探测在后台跑，结果稍后出现在看板上。已有一轮手动探测在跑时返回 409。

### GET /healthz

不需要令牌，返回 `{"status": "ok"}`。

## 原因码（reason）

`request_failed` `rate_limited` `refused` `output_limit` `empty_reply` `stream_cut` `slow_first_token` `stream_stalled` `model_mismatch` `input_tokens_inflated` `wrong_answer` `no_thinking_signature` `forged_signature_accepted` `valid_signature_rejected` `context_lost` `context_truncated` `cache_not_written` `cache_not_read`

## 检查项（checks[].name）

`reply` `first_text` `max_gap` `model` `input_tokens` `answer` `forged_signature` `valid_signature` `recall_code` `context_grows` `cache_write` `cache_read`

## 来源（origin）

按上游返回的消息 ID 的形态判断，不多发请求：

| 值 | 消息 ID |
|---|---|
| `anthropic` | `msg_01` 加一段 base58 |
| `bedrock` | 以 `msg_bdrk_` 开头 |
| `vertex` | 以 `msg_vrtx_` 开头 |
| `other` | 其他形态，说明模型和探针之间有一层自己写了 ID |
| `mixed` | 不止一种来源（一次运行内，或看板的一个时间窗内） |

消息 ID 可以被中转改写，所以来源是端点显示的值，不是证明。一个「渠道 × 模型」出现它保存的运行里没有过的来源时，这一轮的告警里会多一行来源变化；同一轮里同一种变化只报一次，不受告警阈值和冷却时间限制。
