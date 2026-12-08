# M2 对拍报告（批次一：Anthropic 请求成形 / 历史修复 / SSE）

基线：jcode v0.98.1 @ `11952e02ac76fa1c335633e9c6113691c1cf3395`
范围：`jcode-provider-core/src/anthropic.rs`、`jcode-message-types/src/provider_native.rs`、
`jcode-provider-anthropic/src/{lib.rs, history_repair.rs}`、
`jcode-provider-anthropic-runtime/src/{reasoning_request.rs, sse_types.rs}` 中与请求成形、
历史修复、SSE 解码直接相关的部分。HTTP 传输 / OAuth 令牌 / 重试 / OpenAI / Gemini 属 M2 批次二。

## 新增

- `internal/types/providernative.go`：provider-native 项的判定 / 展示 / 文本降级
  （`is_anthropic_server_tool_block`、`provider_native_display`、`provider_native_text_fallback`、
  `ProviderNativeTracker` 配对器，`web_search_call` 的 OpenAI 分支一并移植）。
- `internal/provider/anthropic/`：
  - `caps.go` — 1M 上下文分级（Native1M / OptIn1M / Standard）、reasoning caps 表、
    thinking-always-on（Opus 5.5 / Fable 5.1）、`anthropic_max_output_tokens`、
    `[1m]` / `-YYYYMMDD` 后缀剥离、OAuth 工具名双向映射、beta 头常量。
  - `apitypes.go` — ApiRequest/ApiMessage/ApiTool/ApiSystem/ApiThinking/ApiOutputConfig 等
    wire 类型；所有 MarshalJSON 经 jsonBuilder 按 serde 字段序输出；HTML 不转义
    （types.MarshalCompact）。Marshaler 内一律逐元素编码，避免 encoding/json 自递归。
  - `format.go` — FormatTools（deferred 置尾、全 deferred 提升为 eager、末位 cache 断点）、
    RequestTools（server tools 夹在 eager 与 deferred 之间）、BuildSystemParamSplit
    （OAuth 四块：billing / identity / static 缓存 / dynamic 不缓存）、
    AddMessageCacheBreakpoint（最近两条 assistant 滑动双标记）、
    FormatMessagesWithNative 完整管线。
  - `historyrepair.go` — hoist_late_tool_results（turn 折叠 + anchor 插入 + attached blocks）、
    attached_to_result（图片及其标签归位）、repair_dangling_anthropic_server_tools
    （末尾 server_tool_use 保留 = pause_turn 形状）、dedupe_tool_uses / dedupe_tool_results
    （占位符让位真结果）、rewrite_orphaned_tool_results、answer_unpaired_tool_uses、
    downgrade_native_replay + IsInvalidNativeReplayError。
  - `reasoning.go` — adaptive thinking（display=summarized + binding beta）、手动预算表
    （minimal/low 1024、medium 4096、high 8192、xhigh/max 16384、不超过 max_tokens/2）、
    BuildReasoningRequestParts（thinking/output_config/temperature 三元组）、
    RecoverRejectedReasoning（always-on 保 binding、其余全撤 + temperature 1.0）。
  - `sse.go` — SSE 解析（\n\n 与 \r\n\r\n、部分缓冲）、process_sse_event 全事件映射
    （message_start usage、thinking/tool_use/server_tool_use 累积器、message_delta stop_reason、
    ping→ConnectionPhase、error、未知忽略）、FinalTokenUsage。

## 对拍证据（测试）

`internal/provider/anthropic/`（`go test ./internal/provider/anthropic/` 全绿）：

- 请求体逐字节 golden（OAuth 四块 system + tool cache_control + thinking/output_config + temperature）。
- 上游移植用例：`test_orphaned_tool_result_is_rewritten_as_text`、
  `test_displaced_tool_result_still_answers_tool_use_in_place`（含角色交替 + tool_use 就地应答断言）、
  `test_no_repair_when_tool_results_present`、`test_parallel_image_tool_results_stay_contiguous`、
  `test_dangling_tool_use_repair`（成形半边）、`test_anthropic_thinking_sse_events`、
  `test_parse_sse_event`、cache-breakpoint 三例。
- SSE 全流 golden：message_start→text→tool_use→message_delta→ping→message_stop 的事件序列
  逐一比对；server_tool_use 增量累积后逐字回放、web_search_tool_result 原文直通、
  文本降级摘要（编号 + URL + "No results"/"... and N more"）。

## 文档化偏差

1. `MAX_DISPLAY_RESULTS` 摘要截断语义一致（前 10 条 + "… and N more"），但 Rust 端
   `trim_end()` 与 Go `strings.TrimRight(out, " \t\n")` 等价实现。
2. usage 中 `service_tier` 在 Rust 侧经 UsageInfo 透传后仅用于日志；Go 侧保留在
   SseStreamState.ServiceTier，未接入 TokenUsageEvent（stream.rs 的 TokenUsage 变体无该字段）。
3. 传输层日志（`jcode_logging::warn` 的 moved/dropped 计数、orphan 改写计数）未接入——
   gcode 日志设施随 M2 批次二（HTTP 传输）落地，届时补齐计数上报。
4. `anthropic_max_output_tokens` 的 haiku 分支按前缀 `claude-haiku-4-5`/`claude-haiku-4.5`
   匹配（64k），其余未知代际 32k；与上游 if-chain 语义一致，未覆盖的上游新增分支
   （若有）将在批次二对照 model 目录时复核。
5. `format_messages_with_tools` 的 OAuth 分支在批次二接入 Provider 结构体后按上游签名
   （messages, is_oauth, tools）收敛；当前 `FormatMessagesWithTools(messages, isOAuth, tools)` 已对齐。
6. schema-dialect（input_schema oneOf 归一化）仍挂账，随批次二实现。

## 批次二（HTTP transport + retry + OAuth + metadata + Provider 装配 + native web search）

新增：

- `models.go` — ALL_CLAUDE_MODELS 目录（opus-5-5 旗舰优先）、退役标记（claude-mythos）、
  质量排名、404 "Please use X" 建议解析、`anthropic_fallback_model`、
  `best_available_opus_model`。
- `errclass.go` — is_transient_transport_error 全标记表、is_retryable_error、
  account-limit / Fable 周额度 / model-not-found / reasoning-unsupported /
  OAuth auth 分类。
- `transport.go` — StreamResponse（initial-response 超时=空闲超时 180s、状态码 +
  Retry-After 解析（秒数与 HTTP-date，上限 120s）、OAuth vs API-key 双路径头、
  attribution 头、?beta=true）、逐行 SSE 泵（等价 \n\n 分帧、注释行跳过、
  可重试 SSE error 短路）、UUIDv5(simple) device_id、OAuthRequestMetadata、
  newOAuthRequestID（v4）。
- `oauth.go` — 凭据解析（~/.claude/.credentials.json → CLAUDE_CODE_OAUTH_TOKEN →
  ~/.jcode/auth.json 多账户/legacy）、token 刷新（scoped 优先，invalid_scope 回退
  无 scope，15s 超时）。
- `nativewebsearch.go` — server tool JSON（版本、max_uses、allowed/blocked 域名、
  新版本 allowed_callers=["direct"]）、session_offers_websearch、
  without_local_websearch。
- `retry.go` — RunStreamWithRetries 完整恢复阶梯：退避抖动（±20%）、
  Retrying 阶段事件、OAuth 强制刷新一次、404 模型回退（建议优先 → 目录质量序，
  跳过退役）、Fable 周额度切 Opus、reasoning 自愈一次、native replay 降级、
  瞬态重试 + RetryRollback 回滚。
- `provider.go` — Complete() 装配：server tools → FormatTools →
  FormatMessagesWithNative → reasoning 三元组 → metadata → RequestTools，
  驱动重试流。

对拍证据（`transport_test.go` / `provider_test.go`，全绿）：

- UUIDv5 device_id 算法对拍（sha1 验证，隔离真实 ~/.claude.json）。
- native web search 上游用例移植：默认版本+max_uses、新版本 pin direct、
  allowed/blocked 域名胜负、first-party 门槛、session 需含本地 websearch、
  SDK 自定义 websearch 不替换。
- httptest 端到端：请求头（x-api-key/beta/bearer/UA/attribution/1m beta）、
  SSE→事件序列 golden、Retry-After 7s 保留、可重试 SSE error 短路、
  瞬态断流回滚重试（RetryRollback 事件）、不可重试错误直通、
  404 → "Please use Opus 4.8" → 切换 claude-opus-4-8 且 OnModelSwitch 回调、
  Complete() 全装配（billing/identity/static 三块、adaptive thinking、
  output_config effort、无 temperature、metadata、web_search server tool、
  工具名 Bash→bash 解映射、TokenUsage）。
- 修正 M1 遗留：defaultWebSearchConfig 补 `native_max_uses=5`（上游
  WebSearchConfig::default 的 Some(5)，漏移植会影响 server tool JSON 字节）。

文档化偏差（批次二）：

1. 账户池轮换（has_alternate_account_in_pool / account failover）未移植——gcode
   暂只有单账户，判定点保留（quota/auth 错误且未接受响应时走重试阶梯），
   多账户池随 M4 之后补。
2. jcode 的 usage 探针 / 状态栏里程碑（oauth preflight、eval endpoint）不在
   complete 路径，未移植；相关特征（billing 头、attribution 头）已对齐。
3. Go net/http 的连接池行为与 reqwest 不同：重试时统一换新 Client
   （fresh_transport_client 等价），首次请求共享 Client。
4. fmtError 链拼接（anyhow {:#}）以 errorChain 近似：顶层消息 + 解包链，
   分隔符同为 ": "。
5. 模型目录缓存刷新（catalog_refresh）未移植；目录静态取 ALL_CLAUDE_MODELS。

## 批次三：schema-dialect + OpenAI provider（Responses API + Codex OAuth）

移植范围：

1. **schema-dialect 子系统**（jcode-schema-dialect，2.4k 行）→
   `internal/schema/dialect/`：keyword 分类（Subschema/SubschemaMap/
   SubschemaArray/Data；未知关键字按 Data 防腐）、apply 单一递归
   （allow-list 过滤、one_of→any_of 改写、const→enum、顶层 combiner 拍平、
   全深度 combiner 拍平（Antigravity）、allOf 分支合并、悬挂 required 剪除、
   object 补 properties）、registry 六方言（openai/gemini/anthropic/openrouter/
   antigravity-claude/antigravity-bridge，全部照抄关键字表）、quirks 持久化
   （~/.gcode/schema-quirks.json；GCODE_SCHEMA_QUIRKS_PATH/GCODE_HOME 覆盖；
   load-bearing 关键字永不可丢）。测试：上游 build_tools 三例语义 + anthropic/
   gemini 变换 + quirks 学习与持久化。
2. **OpenAI strict schema**（provider-core openai_schema.rs）→
   `internal/provider/openai/schema.go`：schema_supports_strict（object 无
   properties、additionalProperties:true/object、无类型 property、无类型
   combiner 分支、无 items 约束数组、$ref、无类型信息 property 七类 fail-closed）、
   strict_normalize_schema（全属性 required、可选属性 nullable 化、未知 format
   剥除、additionalProperties:false）、make_schema_nullable、build_tool/
   build_tools（deferred 不进顶层 tools）。测试移植上游 strict 五例。
3. **build_responses_input**（request.rs 全管线）→ `request.go`：user/assistant
   遍历 → raw items（图片 input_image、compaction 体积守门
   9,500,000/10,485,760 字符、openai reasoning 重放无 status、web_search_call
   原样重放/外部 provider_native 降级、function_call + 输出配对/延迟/缺失注入）、
   open_calls 排水、孤儿输出改写 user message（可丢弃占位符）、安全注入、
   按 call_id 重排（真实输出胜过占位符）、additional_tools 按 ToolReference
   插入 function_call_output 之后（前缀字节不变）。测试移植上游 8 例语义。
4. **SSE 流解码**（stream.rs 1161 行 + citations.rs）→ `stream.go`：
   Responses 全事件映射（created/output_text.delta/reasoning.delta/added/
   arguments.delta+done/output_item.done/incomplete/completed/failed/error/
   [DONE]/websocket fallback 通知/明文断流）、并行工具流状态机（identity 别名
   output:/call:/item 三键解析、未命名调用不阻塞、done 快照只发未见后缀、
   快照不一致报错、null/空参数归一化 "{}"）、文本包裹工具调用恢复
   （to=functions.<name>{...}，suffix 清洗）、reasoning 重放去重
   （流式过后不再全量重放）、compaction/web_search_call/image_generation_call
   （落盘 .gcode/generated-images + metadata json）、usage
   （input_tokens_details/prompt_tokens_details 回退、cache_write 可独立存在）、
   stop_reason（commentary phase、incomplete_details.reason、status）、
   citations 渲染（char offset、URL 白名单 http/https、marker U+E200..U+E201
   整体替换、已渲染 Markdown 去重、无效注解静默保留原文）、UTF-8 分块续解码。
   测试移植上游 stream_tests 11 例 + stream_tool_tests 14 例 + citations 5 例。
5. **provider 装配 + Codex OAuth** → `provider.go`/`oauth.go`：
   build_response_request（instructions/input/tools+hosted/tool_choice/
   parallel_tool_calls:false/stream/store:false/include reasoning.encrypted_content、
   API 模式 max_output_tokens、reasoning{effort,summary:auto}、service_tier
   ultrafast 门控、context_management 压缩阈值、prompt_cache_key/retention
   （gpt-5.6+ 省略、扩展保留模型默认 24h、in_memory/24h 归一化））、
   hosted web_search 门控（native_enabled && first_party && 非 codex &&
   session 有本地 websearch；allowed_domains filters；附加时剔除本地工具）、
   image_generation（ChatGPT 模式且非 codex）、effort 归一化/default
   （gpt-5.6-sol→low）/additional_tools 版本门（gpt-5.4+）、端点解析
   （GCODE_OPENAI_API_BASE→OPENAI_BASE_URL→OPENAI_API_BASE，/responses 去重）、
   ChatGPT 后端固定 chatgpt.com/backend-api/codex + originator:
   codex_cli_rs + chatgpt-account-id、Codex OAuth（client
   app_EMoamEEZ73f0CkXaXp7hrann、auth.openai.com、scopes、1455 端口回调、
   refresh grant x-www-form-urlencoded）、瞬态重试（MAX_RETRIES=3、base 1s
   指数退避、RetryRollback 回滚事件、provider-core 瞬态分类器移植到
   internal/provider/transporterr 共享包）。
6. **Anthropic 侧接回**：FormatTools 现在经 dialect.Anthropic 归一化
   input_schema（上游 anthropic_input_schema 等价，顶层 combiner 拍平 +
   强制 properties map）。

测试统计（批次三新增）：dialect 11 例、openai schema 7 例、request 12 例、
stream 25 例、citations 5 例、provider 12 例，全绿。

文档化偏差（批次三）：

1. WebSocket 传输（persistent ws、prewarm、healthcheck、compact ws）未移植——
   仅 HTTPS/SSE 路径；ws 是传输优化，语义等价。
2. swarm effort 映射（swarm/swarm-deep → API effort 按模型 ladder 解析）未移植：
   swarm 功能本身不在 M0–M4；NormalizeReasoningEffort 接受哨兵值存储，
   APIReasoningEffort 拒绝其上网络径。
3. model catalog 快照依赖（model_selection.rs、openai_model_supports_ultrafast
   的目录检查、账户可用性 fallback）未移植——ultrafast 门控近似为非 codex
   放行；目录与可用性随 M4 之后的 catalog 工作补。
4. native compaction 阈值计算（context_window 感知）接线到 agent 循环时补，
   请求字段 context_management 已就位。
5. image_generation 落盘目录用 `.gcode/generated-images`（上游
   `.jcode/generated-images`，D4 写侧改名）。
6. 环境变量 JCODE_OPENAI_API_BASE → GCODE_OPENAI_API_BASE（其余
   OPENAI_* 原样）；quirks 存储 ~/.jcode/schema-quirks.json →
   ~/.gcode/schema-quirks.json（D4）。
7. Go net/http 无 reqwest 的 per-request 中间件栈：Retry-After 解析、
   初始响应超时（initial response timeout）并入 http.Client 超时与错误包装，
   语义等价（断连包装 "connection closed before response headers" 进瞬态分类）。

## 批次四：Gemini provider（Code Assist + Developer API）

移植范围：

1. **请求成形**（jcode-provider-gemini lib.rs）→
   `internal/provider/gemini/types.go`：build_contents（role user/model 映射、
   tool_use→functionCall 带 id、tool_result→functionResponse 反查工具名、
   错误结果包 {"error": ...}、图片 inlineData、非 object 参数归一化 {}）、
   **Gemini-3 thoughtSignature 重放策略**（own→carried-forward 全历史语义，
   本地合成/导入历史不再 400 #339）、DowngradeToolCallsToText 恢复策略
   （调用与结果降级为 `[previous tool call/result]` 文本，Antigravity runtime
   语义）、build_system_instruction_with_tool_guard（有工具时附加
   MALFORMED_FUNCTION_CALL 防护块）、build_tools + gemini_compatible_schema
   （经共享 dialect.Gemini：additionalProperties/propertyNames/uniqueItems 剥除、
   const→enum、oneOf→anyOf、悬挂 required 剪除）。
2. **认证** → `auth.go`：Developer API key 优先（GEMINI_API_KEY→GOOGLE_API_KEY
   →gemini.env，force_oauth 可钉死 OAuth 路线，JCODE→GCODE 改名）、
   Google OAuth（Gemini CLI desktop client 681255809395-…，refresh grant
   x-www-form-urlencoded，60s 提前刷新窗口，单飞锁）、凭据存
   ~/.gcode/gemini_oauth.json，可回退读取官方 CLI 的
   ~/.gemini/oauth_creds.json。
3. **Code Assist 运行时**（runtime lib.rs）→ `provider.go`/`models.go`：
   loadCodeAssist→onboardUser LRO（5s 轮询、free-tier 不带 project 元数据、
   standard-tier VPC-SC 降级）、generateContent 信封（model/project/
   user_prompt_id UUID/request.contents+systemInstruction+tools+toolConfig
   AUTO+session_id）、Developer API 直发内层体（无信封、x-goog-api-key 头、
   models/{model}:generateContent）、模型发现（ListModels 剥 models/ 前缀 +
   loadCodeAssist 全树收集 + 目录缓存 gemini_models_cache.json）、
   HTTP 层（GeminiCLI-tui/0.57.0 UA + x-goog-api-client gl-node/26.4.0 配额
   身份、send_with_retry 两次瞬态传输重试 250ms、generateContent/loadCodeAssist
   的 5xx/429 重试阶梯 MAX=5 base 1500ms 带 Retry-After 提示、daily/billing
   429 不重试、onboardUser 永不自动重放）、模型 404 回退阶梯
   （FALLBACK_MODELS 逐个试、成功即钉住并 OnModelSwitch）、
   schema 拒答恢复（dialect.RecoverFromError 学习 + 单次重试）。
4. **complete() 事件映射**：非流式响应一次性映射 →
   ConnectionType(https)/Authenticating/SendingRequest/WaitingResponse →
   SessionId → Streaming → TokenUsage → 逐 part（text→TextDelta、
   functionCall→ToolUseStart/InputDelta/ToolUseEnd/ToolUseSignature）→
   MessageEnd（finish_reason 小写）。promptFeedback 拦截（"Gemini blocked the
   prompt ({reason})"）、SAFETY/BLOCKLIST/PROHIBITED_CONTENT/SPII/RECITATION
   无内容即报错、finish_message 截断 300。
5. **dialect 补齐**（jcode-schema-dialect rejection.rs + recover_from_error）→
   `internal/schema/dialect/rejection.go`：三类真实拒答 shape（#754 Unknown
   name…Cannot find field、#543/#687 OpenAI 格式与关键字、#655 悬挂 required、
   #713 类型缺失、#495 combiner），escape 去引号、多 fieldViolations 去重收集、
   load-bearing 拒绝不可吸收、学习一次重试一次不循环。顺带修复 quirks 存储
   的测试路径分支未拼文件名的 bug（此前每次读空存储）。

测试统计（批次四新增）：gemini 19 例、dialect rejection 10 例，全绿；
含 httptest 端到端（Developer API 事件序列 golden、Code Assist 信封 +
bearer、模型 404 回退钉住、thought_signature 400 直通、schema 拒答学习重试、
prompt 拦截、ListModels 发现 + 目录缓存）。

文档化偏差（批次四）：

1. Antigravity runtime（独立 provider、antigravity 桥方言 quirks 预置、
   DowngradeToolCallsToText 的完整 wiring）延后——Antigravity 是 M2 范围外的
   第二个 Gemini 形态 provider（计划批准的范围为 Anthropic/OpenAI/Gemini）；
   降级策略本身已随 types.go 就位。
2. login 浏览器流（PKCE + 本地回调端口 + codeassist.google.com/authcode 手动
   粘贴）未移植——gcode 登录编排属 CLI 侧（M3 接线时补），refresh 链路已完整。
3. gemini_cli_command / has_gemini_cli（检测本机 Gemini CLI 作登录辅助）未
   移植；CLI 凭据导入已支持。
4. usage 探针 / catalog_refresh 定时刷新 / available_models_display 与 TUI
   相关部分延后（同 Anthropic 批次二偏差 2/5）。
5. oauth_creds.json 的 expiry_date 解析按 epoch 毫秒数处理；CLI 写 ISO8601
   的情形按无法解析→立即视为过期→走 refresh 降级（行为安全）。
6. 环境变量 JCODE_GEMINI_MODEL→GCODE_GEMINI_MODEL、
   JCODE_GEMINI_FORCE_OAUTH→GCODE_GEMINI_FORCE_OAUTH、
   JCODE_GEMINI_USER_AGENT→GCODE_GEMINI_USER_AGENT、
   JCODE_GEMINI_PROJECT→GCODE_GEMINI_PROJECT（D4 写侧改名）。

## 批次五：provider 门面（provider-core trait 核心）

移植范围（provider-core Provider trait 的 M3 消费子集）→
`internal/provider/provider.go` + `adapters.go`：

1. Provider 接口：Name/Model/SetModel/AvailableModels/
   SupportsImageInput/SupportsCompaction/Fork/InvalidateCredentials/
   Complete(TurnRequest, emit)。OAuth 账户变更器、route selection、
   catalog sharing identity 随 M4 后账户工作补。
2. TurnRequest（messages/tools/system/dynamic_system/resume_session_id/
   max_tokens_override/show_thinking/effort）+ messages_with_dynamic_system_context
   （`<system_context>` 包裹的 in-band user 消息）。
3. 三个适配器：claude（catalog = ALL_CLAUDE_MODELS、Complete 装配
   CompleteConfig/ProviderOptions/RetrySettings）、codex
   （BuildResponsesInput 组装 Input、resume_session_id→prompt_cache_key、
   max_tokens_override→MaxOutputTokens）、gemini（静态目录 + IsGeminiModelID
   校验、Code Assist 状态失效、OnModelSwitch 回写 SetModel、fork 共享
   HTTP client）。

测试：适配器模型生命周期/fork 隔离/目录校验/dynamic system 包装 5 例。

## 状态

M2 完成：三大 provider（Anthropic/OpenAI/Gemini）+ schema-dialect +
provider 门面全部落地，测试全绿。待推送（批次四的 Gemini CLI 公开
OAuth client id 触发 GitHub Push Protection，等待仓库所有者在
secret-scanning unblock 页面放行）。下一步：M3 agent loop + 核心工具。

---

# M3 对拍报告（agent loop + 核心工具）

## M3 批次一：toolcore 契约 + 基础文件工具

移植范围：

1. **toolcore 契约**（jcode-tool-types + jcode-tool-core）→
   `internal/toolcore/toolcore.go`：ToolOutput（title/metadata/images）、
   resolve_tool_name 全别名表（functions. 前缀剥离、shell_exec/Read/multiedit/
   patch/grep→agentgrep/PascalCase OAuth 别名等）、ensure_intent_in_schema
   （每个 object schema 中央注入 required `intent` + 可选
   `accept_large_output` 逃生舱，MCP 代理 schema 同样覆盖）、ToolContext
   （session/message/tool_call 身份、working_dir 解析、stdin 请求通道、
   for_subcall 父作用域 retry-stable 子 id：`len:parent:child` 长度前缀组合）。
2. **image_normalize**（jcode-base）→ `internal/imaging`：四家 provider 接受
   的 png/jpeg/gif/webp 魔数嗅探直通；BMP/ICO/TIFF 解码重编 PNG（x/image，
   纯 Go 无 CGO；ICO 支持内嵌 PNG 与 legacy BMP 双形态）；HEIC/AVIF/SVG/
   损坏数据给模型可读的拒绝原因；PNG/GIF/JPEG/BMP/WEBP 尺寸嗅探。
3. **read 工具**（tool/read.rs）→ `internal/tools/read.go`：双 range 语义
   （start_line/end_line 1-based vs offset/limit 0-based，混用与零值完整
   错误文案）、缺失文件同目录建议（containment 相似度，最多 3 个）、扩展名
   + 前 8KB NUL 密度二进制检测、图片按 20MB 上限走 normalize 附
   labeled_image + 📷 标题（BMP 转 PNG 附 Converted from 说明，#1712）、
   PDF 文本抽取（ledongthuc/pdf 纯 Go，页内 10000 截断、失败降级元数据）、
   `%5d\t` 行号 + 2000 列截断 + continuation hint（两种 style 各自的
   续读参数）。
4. **write 工具** → `write.go`：父目录创建、进程内文件锁、旧内容 diff
   摘要（`42- old`/`42+ new` 20 行上限）、file touch 事件（经
   SetFileTouchObserver 钩子，swarm bus 随 M4+ 接线）、`/dev/null` 创建
   unified diff、旧文件不可读时不宣称权威 diff。
5. **edit 工具** → `edit.go`：edits 数组/单编辑速记互斥、全有或全无
   （失败聚合 `✗ Edit N: ...` 报告 + "Edits apply in order" 提示）、
   flexible_match_hint 三级诊断（trim/缩进/absent）、单编辑输出（紧凑 diff
   + `%4d│ ` 上下文 ±3 行）、多编辑输出（✓ 逐条 + Diff: 摘要 30 行）、
   file_diff attach（```diff 围栏 + metadata.diff 权威 unified diff，
   context radius 3、`\ No newline at end of file`、控制字符文件名引用）。
   自研 LCS 行 diff 对齐 similar::TextDiff 的 unified 渲染
   （`@@ -37,7 +37,8 @@` hunk 合并、`,1` 省略、空 range 前移一位）。
6. **ls 工具** → `ls.go`：默认 ignore 表 + 用户 pattern、目录优先排序、
   隐藏文件跳过、深度 5、100 条目截断 + files/directories 计数；
   自研 globMatch（`**`/`*`/`?`）。
7. **config_edit_notice + change_report** → `confignotice.go`：活跃
   config.toml 写入后追加 per-key 变更报告（dotted key 扁平化、值 JSON
   渲染、live now/needs restart 分区、TOML 解析失败显式 WARNING）；
   ConfigPathProvider 由 app 注入。

测试统计（批次一新增）：toolcore 5 例、imaging 4 例、tools 10 例
（上游 file_diff/edit/read/ls 用例移植 + unified diff golden 全量断言），
全绿。

文档化偏差（M3 批次一）：

1. swarm bus（Bus::global FileTouch 事件）改为进程内 observer 钩子
   （SetFileTouchObserver），事件 shape 保持一致；多进程 swarm 协调随 M4+。
2. edit_stats 遥测记录（usage 统计）未移植——M2 已声明的 telemetry 整体
   延后项的一部分。
3. PDF 文本抽取用 ledongthuc/pdf 替代 pdf_extract crate：纯 Go 无 CGO 约束
   下的最近等价物；页面分隔符（\x0c）与降级行为保持一致，抽取格式细节
   （空格重建）可能有差异。
4. ICO 解码自实现（x/image 无 ICO）：现代 PNG-内嵌与 legacy BMP-内嵌两形态
   已覆盖，罕见特例（调色板边界）可能拒绝并给出可读原因。
5. config change_report 的 liveness 分区（gateway/acp/launch_hotkeys 需
   重启）照抄；gcode 侧配置节名如后续分叉需同步此表。

## M3 进度

批次一完成。剩余：批次二 agentgrep（上游独立 crate 6.3k 行，含 smart DSL/
outline/find 模式与置信度评分）、批次三 bash PTY、批次四 webfetch/websearch
+ mcp、批次五 agent 主循环（agent.rs 1226 行 + agent/ 10.5k 行）。

## M3 批次二：agentgrep 引擎与工具

移植范围（agentgrep crate v0.1.7，6.3k 行 Rust）→ `internal/agentgrep` +
`internal/tools/agentgrep.go`：

1. **structure.rs** → structure.go：per-language 行扫描符号检测（rust
   fn/struct/enum/trait/impl 含 pub(crate)/async/generics 剥离、ts-js
   function/class/interface/箭头函数、python def/class、markdown 标题、
   generic SECTION 大写段）、行区间 finalize（下一 item 起点或 EOF）、
   detect_language 扩展名表、infer_role 路径角色（test/docs/ui/auth/
   provider/config/handler/implementation/generic）。
2. **search.rs** → grep.go + rg.go：rg 快路径（`--no-config`、fixed-strings/
   regex `-e` 传参防 `-` 前缀解析、`--follow`、`--no-messages`、hidden/
   no-ignore、`-g` glob、自定义 `--type-add/-t` 实现 glob∩type 交集语义、
   exit 0/1/2 语义、NUL 分隔 paths-only、`path:line:col:text` 冒号路径
   前向重切）+ 原生 walker 兜底（默认 ignore、gitignore/rgignore 基础规则、
   隐藏跳过、符号链接 follow、字节序确定性排序）；结构分组（file-scope
   组前置、符号组按文件序、≥12 匹配时 max 8 组/2 other、≥24 匹配跳过结构
   抽取走 dense file-scope）；matcher（literal contains / regex）。
3. **find.rs** → find.go：tokenize（字母数字+下划线）、path/symbol/text
   证据评分（full query 120 / token 25 / symbol 8×4 cap / text 4 / role 20、
   role boost +20、docs -25、test -15、无证据即弃）、top 8 symbols、
   score 降序 + path tie-break、max_files 截断。
4. **outline.rs** → RunOutline + RenderOutlineOutput。
5. **render.rs** → render.go：grep 渲染（query/matches 头、symbols 行、
   `- kind label @ a-b`、`- @ line text`、paths_only、max_regions 截断 +
   "more matches omitted (max_regions=N)"、非代码文件 3 行 cap）、240 字符
   match 行压缩（match 前 80 字符上下文 + `[truncated: N chars before/after]`）、
   find/outline 渲染 shape。
6. **workspace.rs** → 收敛进 grep.go（walker/read_text_file NUL 检测/
   normalize_file_type 别名）。
7. **工具包装**（tool/agentgrep.rs + args.rs）：schema（mode enum
   grep/find/outline/trace、query/file/terms/regex/path/glob/type/max_files/
   max_regions/paths_only，无内部字段泄漏）、mode 默认 grep、
   resolved_search_scope（file→root+basename glob、目录→root）、match-all
   glob 剥离、find 未定向空 query 拒绝、outline file/query/first-term 与
   file-valued path 容错、exact-file 过滤（grep/find 各自的 result 过滤 +
   计数重算）、错误统一 `agentgrep {mode} failed after {ms}ms: {detail}`、
   无 session cwd 且无绝对路径拒绝。

测试：agentgrep 包 11 例（上游 structure/find/render/glob/walker 断言 +
rg/native 双路径对拍、`-` 前缀 query、非法 regex hint）+ tools 2 例
（mode 矩阵、cwd 守卫）。全绿，全仓 gate 通过。

文档化偏差（M3 批次二）：

1. trace/smart 模式（smart_dsl.rs + smart_engine.rs，1.3k 行）未移植：
   terms 解析报错后指引用 grep/find/outline，schema 枚举保留 trace 以便
   后续批次接入；跟批（M3 收尾或 M4 前）补齐。
2. rg 缺失时原生 walker 是兜底而非逐字节等价：ignore 规则子集
   （无 `**` 目录重锚定、无字符类、无嵌套 .gitignore 优先级 beyond 目录
   前缀），rg 路径语义为准。
3. 非 UTF-8 路径的 disambiguate（`#b=` + hex token 流）简化为
   lossy + 整体 hex 后缀，行为差异仅影响非法字节文件名（罕见）。
4. 前台 5s 预算转后台任务（AGENTGREP_FOREGROUND_BUDGET → background
   registry）未移植——后台任务基础设施随 agent 主循环（批次五）落地；
   当前同步执行，5s 预算常量已导出备接。
5. 多线程并行文件处理（thread::scope chunk）以单 goroutine 顺序处理
   替代（rg 快路径下吞吐已足够；原生路径处理大仓时慢但语义一致）。

## M3 批次三：destructive gate 与 bash 工具

移植范围（jcode-command-risk crate 1.5k 行 + tool/bash.rs 1577 行 +
bash_destructive_gate.rs）→ `internal/cmdrisk` + `internal/tools/bash.go`：

1. **tokenize.rs** → tokenize.go：引号解析（单引号原样、双引号转义集、
   反斜杠）、`>`/`>>`/`>|` 截断重定向目标标记、`&&`/`||`/`;`/`|`/括号
   分段与 receives_pipe 传播、heredoc body 剥离（#922：per-context 引号
   状态扫描，`"$(cat <<'EOF'` 内层 heredoc 仍剥离、单引号内 `<<` 惰性、
   `<<<` here-string 跳过）、`$()`/反引号 embedded_substitutions 递归评估
   （#1753）。
2. **paths.rs** → paths.go：词法 expand（`~`/`$HOME`/`${HOME}`/
   `$JCODE_SCRATCH_DIR` 完整前缀，`$HOME_BACKUP` 不误扩、未解析变量不
   归一化）、`..` 归一化（非符号链接感知）、绝对/递归保护路径四档表
   （系统精确/系统递归、凭据 store 递归、home 子目录精确——gcode 增加
   `.gcode`）、glob 父目录边界判定（bare `~/*` 即灾难级、cwd/临时目录内
   glob 降为 Low）、/dev 设备节点拒绝。
3. **lib.rs** → risk.go：destructive/wrapper/shell/conditional 命令表、
   wrapper 剥离（各自吃值 flag 表、`command -v` 白名单、`env -S` 拒绝、
   裸数字操作数）、shell 内联脚本递归、find 专属评估（`-delete`、
   `-fprintf` 输出目标、`-exec` payload 只读白名单 cat/readlink/简单 sed
   打印脚本、`{}` 根替换）、管道供源与无目标升级、`dd of=` 键值拆解。
4. **gate.rs** → gate.go：Catastrophic 永拒（不可 justification 解锁）、
   Confirm 反思提示（对照用户实际请求的检查清单）、justification 实质性
   判定（≥25 字符 + 纯肯定词拒绝表）——盲重试原样失败。
5. **bash 工具**：schema（command 必填、timeout 毫秒描述、run_in_background/
   notify/wake/stall_wake_seconds/justification）、destructive gate 先于
   后台分发、repo dev_cargo.sh cargo 包装（无脚本时惰性）、file_edit_hint
   （sed -i/perl -i/python|node 写文件三类原地改写提示）、前台执行
   （`bash -c` + GCODE/JCODE_SESSION_ID + 磁盘后备 scratch 目录
   （GCODE_HOME/scratch，#1718 等价）+ setpgid 进程组、超时 SIGKILL 全组 +
   timeout_message 毫秒提示）、输出 30000 字节 UTF-8 边界截断 +
   `Exit code: N` + 空输出文案、stdout/stderr 合流保序、后台执行
   （进程组分离、输出/状态文件、任务注册表 `bg-{pid}-{n}` + JCODE_PROGRESS
   指导文案）。

上游澄清：bash 工具前台路径是管道而非 PTY（PTY 仅 TUI 交互 shell 使用），
stdin 探测依赖 /proc（Linux）且需 agent 主循环的 stdin 请求通道——批次五
接线；本批次 StdinRequest 通道保持 nil。

测试：cmdrisk 13 例（上游 paths/gate/assess 全关键断言：#604 命令集、
home 全拼写、../.. 逃逸、链式、heredoc 数据、sudo/sh -c 剥离、find -delete、
dd 设备节点、盲重试、justification 实质性）+ bash 工具 7 例（hint 正反集、
UTF-8 截断、scratch 接线、stderr/exit code、超时杀树、gate 集成、后台
注册表）。全绿，全仓 gate 通过，已推送。

文档化偏差（M3 批次三）：

1. 超时不晋升后台（upstream timeout → background registry adopt）：后台
   任务注册表本批次已落地最小版（spawn/输出文件/状态文件/查询），但
   `bg` 工具与 agent 唤醒集成随批次五；前台超时当前杀进程组并报 124。
2. reload-persistable 前台路径（graceful shutdown 时 detached 续跑）未
   移植——依赖 TUI 重载生命周期，随 agent 主循环补。
3. stdin 探测（/proc 等待循环 + StdinInputRequest 服务）随批次五。
4. 进度解析（JCODE_PROGRESS/CHECKPOINT marker + heuristic 42%/3/10/相位
   行）已随 BACKGROUND_PROGRESS_GUIDANCE 文案入库，解析器接线后台任务
   状态流随批次五。
5. Windows cmd.exe 路径不移植（目标环境 darwin/linux）。

## M3 批次四：webfetch / websearch / mcp

移植范围（tool/webfetch.rs 539 行 + tool/websearch.rs 892 行 +
tool/mcp.rs 1156 行 + jcode-base/src/mcp/tool.rs dispatch 命名与
protocol.rs/client.rs stdio 主路径）→ `internal/tools/webfetch.go`、
`internal/tools/websearch.go`、`internal/tools/mcp.go`、`internal/mcp`：

1. **webfetch**：URL 校验（http/https 前缀）、30s 默认/120s 上限秒超时、
   5MB 流式读取上限（Content-Length 预检 + 分块截断）、UA
   "Mozilla/5.0 (compatible; JCode/1.0)"、三格式（html 原样/text/markdown，
   markdown 仅对 text/html 转换）、40000 字符截断（字符边界 + 优先最后
   换行 > 50% 处）、"(output truncated to N of M chars…)" 尾注。
   HTML 转换移植上游静态正则全家：script/style/注释剥离、10 个
   non-prose chrome 标签（nav/aside/form/noscript/svg/iframe/template/
   select/dialog/canvas——刻意不含 header/footer，文章署名保留）、
   属性值含 `>` 的标签正则（Parsoid data-mw JSON 不泄漏）、链接渲染
   （空文本丢弃、#fragment 丢弃、>300 字符 URL 只留锚文本）、
   strong/em/code/pre>code、空 bullet 清理、实体解码。
2. **websearch**：DDG POST 表单（GET 已被反 bot 拦截——上游 #shape 注释
   同款修复）、anti-bot 挑战页检测（anomaly/captcha/cloudflare 10 标记，
   HTTP 200 + 零结果歧义消除）、Bing API key（GCODE_BING_API_KEY）→
   b_algo HTML 抓取回退、SearXNG JSON 端点（GCODE_SEARXNG_URL）、custom
   模板（GCODE_WEBSEARCH_CUSTOM_URL，SearXNG 形状）、引擎顺序
   （`native` 不本地执行 → duckduckgo+bing 回退、去重保序）、
   GCODE_WEBSEARCH_FALLBACKS 空格分隔回退链、uddg= URL 解包、
   实体解码 7 项、"No results found" 引导文案。
3. **mcp**：dispatch_name（`mcp__server__tool`、非 [A-Za-z0-9_] 全部
   归一 `_`（含连字符）、64 上限 + FNV-1a `server\0tool` 稳定哈希后缀、
   冲突 `-2` 后缀唯一化）→ `internal/mcp`；JSON-RPC 2.0 stdio 客户端
   （换行分帧、initialize 握手 2024-11-05、notifications/initialized、
   tools/list、tools/call、通知行跳过）；Manager（GCODE_HOME/config.toml
   [mcp_servers.*] 表解析 command/args/url、connect/disconnect/list 生命周期、
   connect 序目录）；mcp_search（MatchRank Name>Description、description-only
   命中在存在 name 命中时整体丢弃、fit_search_results 三段预算收敛：
   全量→描述对半 clip 至 120 下限→前缀全详 + 尾部 name-only、
   estimate_tokens=(chars+3)/4、6k token 预算、accept_large_output 逃生、
   tool_references metadata ≤32）；mcp_call（content 块文本拼接、
   isError→error、空输出文案、mcp__ 别名）；mcp 管理（list/connect/
   disconnect）。

测试：webfetch 6 例（chrome 剥离、header/footer 保留、链接渲染、注释/
属性泄漏、截断含多字节边界）、websearch 6 例（Bing HTML/DDG HTML/
SearXNG 形状解析、anti-bot 双检测、引擎顺序 native 回退+去重）、
mcp 9 例（dispatch 归一/哈希/冲突、rank 三态、fit 预算、call 渲染、
stdio 端到端假 server、config 表解析、Manager 生命周期）。全绿，全仓
gate 通过，已推送。

文档化偏差（M3 批次四）：

1. MCP 远程传输（streamable HTTP/SSE）与 OAuth 流（remote.rs/oauth.rs
   约 2.4k 行）未移植——`url` 字段解析后报"仅支持 stdio server"；随
   后续批次补齐。
2. mcp pool/schema_cache/budget（进程池、schema 缓存、输出预算细控）
   以简化 Manager 代替；MCP 输出 25k token 上限未移植。
3. websearch custom 配置取环境变量（GCODE_WEBSEARCH_CUSTOM_URL）而非
   config.websearch.custom 完整结构（headers/方法/JSON pointer 映射
   简化为 SearXNG 形状直读）。
4. 会话级 MCP alias allow/deny（registry 钩子）未接——随 agent 主循环
   批次五接线 toolcore.ToolContext 时补。
5. DDG/Bing 请求头与上游逐字一致（UA/Accept/Content-Type）；SearXNG
   json format 参数依赖实例配置。

## M3 批次五：agent 主循环（M3 收官）

移植范围（agent.rs 1226 行 + agent/turn_loops.rs / turn_execution.rs /
tools.rs 主路径）→ `internal/agent`：

1. **registry.go**（tool/registry.rs 面）：精确名 + MCP dispatch 别名路由、
   首注册胜出、注册序 Definitions（EnsureIntentInSchema 注入）、
   validation_error 移植（malformed/non-object JSON → user 侧 error
   tool_result，重置 malformed 轮计数语义随钩子补）。
2. **agent.go**（run_once + run_turn 主循环）：流式消费
   （TextDelta/TextSuffixReplace 后缀替换/ToolUseStart 去重/ToolInputDelta
   per-id 聚合/UseEnd finalized→ToolCall/MessageEnd/TokenUsage）、
   助手消息 tool_use 块持久化（thought_signature 保留经 ToToolUseBlock）、
   无 tool call 即终结文本；有则逐个执行（toolcore.ToolContext
   ExecutionAgentTurn + WorkingDir）并以 user ToolResultBlock 回填、
   工具输出历史上限 512*1024 字符 + 上游截断告示原文、未知工具/校验失败
   → error result 进 transcript 而非中断、空输出文案。
3. **重试/防呆阶梯（常量级对拍）**：MAX_CONTEXT_LIMIT_RETRIES=5（
   context-limit 错误分类器 8 关键词 → 重试）；MAX_EMPTY_POST_TOOL_
   CONTINUATION_ATTEMPTS=5（工具结果后瞬时空响应不静默终结——空助手
   消息不入 transcript，保证下次请求仍以 tool result 结尾）；批处理催促
   （连续 3 轮单工具 → BATCH_NUDGE system-reminder 注入下一请求，batch
   工具在册才注入）；MaxTurns 安全阀（0=上游无界）。
4. **锁表面**：LockTools 首请求冻结工具列表（MCP 异步注册不破缓存，
   #206 语义简化为手动 UnlockTools）；compaction/reset 解锁。

测试 9 例（脚本化 Provider 多轮全链路、批处理催促注入捕获、空响应
防呆 5 连退避、context-limit 重试上界、malformed 输入、512k 历史上限、
未知工具、别名路由）。全绿，全仓 gate 通过，已推送。

文档化偏差（M3 批次五）：

1. TUI 双向面未接：soft interrupt queue / graceful shutdown signal /
   background tool signal / stdin_request 通道以字段位保留（nil 默认），
   随 TUI 批次接线；bus ToolEvent 简化为 OnToolStart/OnToolEnd 钩子。
2. memory 注入、KV-cache monitor、cache_tracker、provider-native items
   回放、SDK tool results、compaction 联动（auto-compact 保留重试计数
   外壳）随 M4/后续批次。
3. tool_markup_recovery（模型输出 `<>` 包裹工具调用的恢复解析）、
   response_recovery（截断 JSON 修复）、interrupts 精细分类未移植。
4. idle_hibernation/inline_tail/status/streaming（TUI 流式渲染协作）
   属 TUI 批次。
5. 命令面（print 模式 CLI、session 命令）随 M4 会话存储后接。

## M3 里程碑小结

M0–M3 全部落地：协议层（types）、Provider 层（anthropic/openai/gemini +
OAuth）、核心工具（read/write/edit/ls/diff/glob/grep/agentgrep/webfetch/
websearch/mcp/bash + destructive gate）、agent 主循环、会话外设
（config/lock/pdf/imaging/embedding）。TUI 行为等价口径、外围集成按
计划不做。后续批次：M4 SQLite 会话存储 + jcode 互操作、MCP 远程传输/
OAuth、tool_markup_recovery、agent memory/compaction 接线。

## M4 批次一：会话持久化（snapshot + journal）与 jcode 互操作

关键对拍澄清：目标原文写"M4 会话 SQLite 存储"，但上游 v0.98.1 实际
不使用 SQLite——jcode-base/src/session/persistence.rs（926 行）+
journal.rs + storage_paths.rs + jcode-storage 的持久化模型是**每会话
一个 JSON snapshot（<id>.json）+ 追加式 JSONL journal（<id>.journal.jsonl）**
（journal meta 里 metadata_requires_snapshot 判定 + checkpoint 折叠）。
按对拍原则跟随上游盘面格式（这同时使 jcode 数据互操作天然成立），
故未引入 SQLite；modernc.org/sqlite 不再需要（若后续上游引入再议）。

移植 → `internal/sessionstore`：

1. **盘面布局**（storage_paths.rs 逐字）：<home>/sessions/<id>.json、
   journal = 文件名主干 + ".journal.jsonl"（非扩展名替换）；gcode home
   解析 GCODE_HOME → ~/.gcode。
2. **save_inner 主路径**：checkpoint（snapshot 原子写 tmp+rename + journal
   删除）触发于首次保存/向量收缩/meta 变更；否则 JournalEntry
   （meta + append_messages snake_case，jcode 字段兼容）追加 journal。
3. **load_from_path**：snapshot 读入（read_json_with_recovery：主文件
   损坏 → .backup 回退）→ snapshot 内 message id 去重 → journal 重放
   （JournalReplayDedupe：重放已在 snapshot 的 id 计为 stale 丢弃）→
   glued 行 salvage（`{"meta":` 边界切分，撕裂写恢复）→ 损坏行计 corrupt
   → schedule_checkpoint_after_corrupt_journal（下次 Save 重写干净
   snapshot 并删 journal）。
4. **ListSessions**：sessions 目录 *.json（排除 .backup），updated_at
   新→旧。
5. **ImportJcode**：$JCODE_HOME（或 ~/.jcode）→ gcode home 的字节级
   复制（格式同构），已存在 id 跳过，journal 随行。

测试 8 例（roundtrip、收缩 checkpoint 删 journal、stale 重放去重、
glued salvage、损坏 journal 恢复、.backup 回退、列表排序、import 双跑）。
全绿，全仓 gate 通过，已推送。

文档化偏差（M4 批次一）：

1. SessionJournalMeta 覆盖上游字段子集（parent/title/custom_title/
   system_prompt/model/provider/status）；env_snapshots/memory_injections/
   replay_events 的 append 载体已留 RawMessage 位，字段随 memory/compaction
   批次接。
2. SAVES_IN_FLIGHT 守卫、migration lease（跨机迁移拒写）、transcript
   stripped 拒 checkpoint、snapshot shrink 字节护栏、decay_old_tool_images、
   load_telemetry 计时未移植（前两者随并发/TUI 批次，后者为观测面）。
3. journal meta 的 metadata_requires_snapshot 全字段比较简化为 checkpoint
   触发条件（首次/收缩/损坏）——model/provider/status 变更走 journal
   apply 也正确回放，只是下次 checkpoint 才固化为 snapshot，与上游
   行为等价（上游同样允许 meta 随 journal 存活至下次 checkpoint）。

## M4 批次二：agent 持久化接线、session_search、import-jcode CLI（M4 收官）

移植 → `internal/agent/persistence.go`、`internal/tools/sessionsearch.go`、
`cmd/gcode`：

1. **agent↔sessionstore**：ToStoredMessage（role+index+内容 SHA-256 前
   16 hex 稳定 id——重复保存同前缀在 journal 重放下保持去重安全）、
   WirePersistence(store)、PersistTranscript（working_dir/model/provider
   回填，status 缺省 active）；run_turn 在每个工具轮后与最终分支保存
   （崩溃保留已完成工作，对拍上游 per-save 语义的常量级近似）。
2. **session_search**（tool/session_search.rs + jcode-session-types
   渲染器）：QueryProfile（小写分词 + 停用词表剔除；raw 空与纯停用词
   两种错误文案分立——"Query cannot be empty." vs "too generic after
   removing common stop words"）、limit 10/50、max_per_session 1/20（
   会话多样性默认 1）、context_before/after 0–5、working_dir 过滤、
   role 过滤、include_current/tools/system 开关（默认排除当前会话与
   工具噪音）、扫描上限 10000、命中结构（Source/Session ID/Title/
   Working dir/Model/Updated/Match #n (role) + Snippet + 上下文行）、
   "## Found N results" 头部与 defaults/Scanned 元信息行、无结果引导
   文案；扫描经 sessionstore.Open（snapshot+journal 全量重放）。
3. **import-jcode CLI**：`gcode import-jcode [jcode-home]`（JCODE_HOME →
   ~/.jcode 默认源，GCODE_HOME 目标），import/skip 计数与退出码
   （无源目录 = usage error 2）；M0 规划表 import-jcode 标记为已实现。

测试：agent 持久化跨重载 1 例（4 消息全链路落盘重放）、session_search
3 例（命中/渲染、停用词门、目录/role/多样性/空查询/无结果）、CLI
import-jcode 2 例（缺源 usage、导入+跳过重导）。全绿，全仓 gate 通过，
已推送。

文档化偏差（M4 批次二）：

1. session_search 索引面（session_search_index.rs 654 行：索引文件、
   spawn_recent_index_warmup 预热、IndexFileSpec 增量、外部源
   conversation_search）以目录直扫代替——万级会话目录的索引优化未移植；
   external/conversation_search 随外围集成批次（规划不做）。
2. after/before/provider/model/source/saved/debug/canary 过滤器与
   exhaustive 扫描开关未移植（schemas 已留 limit/role/context 面）。
3. 渲染器 short_name/外部 source 标注/外部会话计数行简化（单源 jcode）。
4. agent 持久化 ids 为内容派生（上游 message id 由 id 模块生成后持久），
   语义等价（重放去重安全）但 id 字面值不同——jcode 互操作按结构不按
   字面 id。

## M4 里程碑小结

M4 完成：会话持久化（snapshot+journal，jcode 盘面格式同构）、恢复
（backup/损坏 journal/撕裂行）、agent 接线（turn 级保存）、session_search、
import-jcode CLI。M0–M4 核心可用版全部落地。运行面：`gcode import-jcode`
可用；`run`/`resume`/`serve`/`doctor`/TUI 按 PORT_PLAN 尚属后续里程碑
（M5+），不在本 goal 的 M0–M4 范围内。

## M4 批次三：run / resume / doctor CLI 接线（端到端打通）

M4 收官追加批次（用户验收驱动）：把 M1–M4 的库层装配成可运行的二进制。

移植 → `internal/appcore/runtime.go` + `cmd/gcode/commands.go`：

1. **appcore 装配层**：LoadConfig（config.toml over defaults，缺文件=
   defaults）、BuildProvider（GCODE_PROVIDER/GCODE_MODEL 环境覆盖 +
   config provider.default_provider/default_model；claude：ANTHROPIC_API_KEY
   直连 → OAuth 链（native Claude Code 凭据 → env → jcode store，过期
   RefreshClaudeTokens 刷新）；codex：CODEX_API_KEY → ~/.codex/auth.json
   OAuth；gemini：Code Assist 首调握手）、BuildRegistry（12 工具）、
   Assemble（agent + persistence 一体）、RunHeadless。
2. **CLI**：`run <prompt>`（流式 TextDelta 透传 + 工具 `[name] (ok|error)
   summary` 行 + 会话 id 尾注）；`resume [session] [prompt]`（无参列
   最新 10 个会话；有参经 snapshot+journal 全量重放恢复、prompt 继续
   并 fork 新会话 id、源会话保持不变）；`doctor`（home/config/凭据/
   12 工具清单/会话计数，静态检查无网络，问题项 ✗ + exit 1）。
   agent 增加 Hooks.OnEvent 流式观察钩子；sessionstore.Store 暴露
   Path()/Home()。
3. **真实环境验证**（本机，非测试桩）：
   - `doctor`：全检查项正确输出（本机：config 有、15 会话、无 Claude
     OAuth → ✗ 如实报告）。
   - `resume` 无参：列出真实 15 个 jcode 导入会话（408/258/183 消息）；
     `resume <real>` 恢复 438 条消息 = 408 snapshot + 30 journal 重放
     —— journal 重放链路在真实 jcode 数据上验证通过；未知 id 报错
     exit 2。
   - `run`（codex 凭据存在）：凭据加载 → 请求构造 → HTTP 发送全链路
     打通，终点为网络层超时（api.openai.com 本机直连不可达、系统无
     代理）；api.anthropic.com 可达（403 无凭据）——设置
     ANTHROPIC_API_KEY 或在有出口网络的机器上即可完成真实模型响应
     验证。
4. 测试：CLI 3 例（doctor 全检查、run 用法/无凭据错误、resume 列表/
   恢复/未知 id 三态）；规划表 serve 为唯一剩余占位命令。

文档化偏差（M4 批次三）：

1. CLI 系统提示为紧凑版（jcode 完整 prompt bundle 随 TUI 批次）。
2. 工具面 12 个：glob/grep/find/apply_patch/replace/batch/task 等上游
   其余工具未注册（agentgrep 覆盖搜索面；其余随后续批次）。
3. OAuth 刷新后的凭据不回写存储（内存内有效至进程退出）——上游
   persistence 到 auth 文件随账户批次。
4. `resume` 的跨会话 fork 未复制 source 会话的 parent 链（新会话
   status/working_dir 全新）。

## M4 批次四：OpenAI-compatible provider（用户验收驱动追加）

用户环境仅有 OpenAI-compatible 端点。对拍事实：上游 openai-compatible
路线仍走 Responses 线路（jcode-provider-openai 只有 build_responses_input）；
而常见兼容端点（DeepSeek/Moonshot/vLLM/网关）只实现
/v1/chat/completions。为使 gcode 在该环境真实可用，新增 chat-completions
线路作为**文档化的 gcode 侧扩展**（config `api` 显式选择，不做自动探测，
不违背上游 Responses 主线的对拍口径）。

实现：
1. `internal/provider/openai/chatcompletions.go`：/chat/completions SSE
   流（stream_options.include_usage）、消息转换（system 前缀、assistant
   tool_calls、role:tool 配对去 pending）、工具 schema 映射
   function.parameters、增量解析（delta.content → TextDelta；
   tool_calls 起始→ToolUseStart + ToolInputDeltaFor；finish_reason/
   流尾→ToolUseEndFor——chat 线无显式 per-call end 的补足；usage→
   TokenUsageEvent；[DONE]→MessageEnd）、HTTP 错误带响应体上下文。
2. adapter 分流：OpenAIOptions.WireAPI/BaseURL/APIKey；"chat-completions"
   → ChatCompletionsStream，默认仍 Responses（上游主线不变）。
3. appcore 命名 provider：`[providers.NAME]` 表（provider_type
   openai-compatible/anthropic-compatible/gemini、base_url、api_key_env/
   api_key、api、default_model），GCODE_PROVIDER=NAME 或
   provider.default_provider 选择；环境快捷路径 OPENAI_API_KEY +
   OPENAI_BASE_URL 经 codex 线路亦可用。doctor 列出命名 provider。
4. 测试：假 SSE server 7 例覆盖（文本/工具调用分段增量/usage/[DONE]/
   请求形状/消息配对/HTTP 错误）+ appcore 3 例（命名装配、键缺失错误、
   类型分派）。全绿，全仓 gate 通过。

用法（config.toml）：

    [providers.deepseek]
    provider_type = "openai-compatible"
    base_url = "https://api.deepseek.com/v1"
    api_key_env = "DEEPSEEK_KEY"
    default_model = "deepseek-chat"

    然后 GCODE_PROVIDER=deepseek gcode run "…"（或写 provider.default_provider）。

## M4 批次五：replace / apply_patch / batch 工具（真实使用驱动）

用户 OpenAI-compatible 端点验证通过后，按"日常使用最先撞到的缺口"回填
M4 批次三记录的偏差 #2。对拍事实：上游无独立 glob/grep/find 工具（搜索
面就是 agentgrep），缺失的是 replace / apply_patch / batch 三个高频工具。

移植（crates/jcode-app-core/src/tool/，逐算法对拍）：

1. **replace**（replace.rs 406 行）：字面量/regex 双模式（regex=true 时
   Rust regex 语义 → Go regexp，$1/${name} 展开、字面量模式不展开）、
   目录遍历（含隐藏文件、跳过 .git、相对 glob 过滤、单文件直通）、
   expected_count 全有或全无、dry_run 报告 UnifiedDiff 不写盘、
   "Replaced N match(es) in M file(s)" + per-file 计数 + diff 输出、
   零匹配干净报错。
2. **apply_patch**（apply_patch.rs 828 行）：`*** Begin Patch` 解析器
   （Add/Delete/Update File、`*** Move to:` 改名、@@ 上下文、' '/'-'/'+'、
   `*** End of File` 锚点、无 @@ 首块）→ compute_replacements
   （seek_sequence 前向 + EOF 锚定从尾搜、精确优先再 trim-end 容忍、
   空老行=插入、尾部空行宽容）→ apply_replacements → 单文件原子；
   冲突 hunk（同文件不同操作）预检拒绝、整批失败不落盘。
3. **batch**（batch.rs 386 行）：子调用并行执行、subcall id
   `batch-<n>-<tool>`、结果按原始顺序渲染、每子调用 50000/n 截断
   预算、`--- [n] tool ---` 分节 + "Completed: X succeeded, Y failed"、
   失败子调用错误内联。agent 循环的 batch nudge 自动识别新工具。
4. 注册面 12 → 15 工具；agentgrep 导出 MatchGlobPath 供 replace
   过滤复用。

测试：14 例（replace 字面量多文件/计数门/regex 捕获组/dry_run/零匹配；
apply_patch 三类 hunk/无 @@ 首块/EOF 追加/原子失败/找不到上下文；
batch 并行/混合成败/空批次）。全绿，全仓 gate 通过。

文档化偏差（M4 批次五）：

1. replace 的 ignore 语义：上游用 ignore::WalkBuilder（.gitignore/
   .ignore 链）；Go 侧为 .git 跳过 + glob 过滤（.gitignore 尚未接
   agentgrep 的 ignore 链——后续随 agentgrep 对拍批次补齐）。
2. apply_patch 的 file_lock/edit_stats/Bus 发布（上游 TUI 事件面）
   未移植（TUI 批次范围）。
3. batch 子调用的 images 聚合未移植（无图像工具面）。

## M4 批次六：上下文自动压缩（compaction）接线

真实使用第二个高频缺口：长会话撞上下文上限直接失败。移植
jcode-compaction-core（1371 行中的核心纯函数）+ base CompactionManager
的响应式应用路径。

移植内容（internal/agent/compaction.go）：

1. 常量与提示词：CHARS_PER_TOKEN=4、RECENT_TURNS_TO_KEEP=10、
   MIN_TURNS_TO_KEEP=2、结果截断 500 字符、SUMMARY_PROMPT 逐字、
   `## Previous Conversation Summary` 摘要块包装。
2. build_compaction_conversation_text：User/Assistant 平面转录、
   [Tool: name - input]、[Result: content]（500 截断）、先验摘要
   `## Previous Summary` 标题（链式压缩）。
3. build_compaction_prompt：200k 字符预算 + 截断边界（UTF-8 安全）。
4. safe_compaction_cutoff：向后生长保留尾缀直至每个 tool_result 的
   tool_use 同在尾缀内；找不到则不压缩（0）。
5. chooseCompactionCutoff：保留最后 10 个 user turn（不足则最少 2、
   再少不压缩）→ safe cutoff 修复配对。
6. agent 接线：isContextLimitError 命中后不再只重试——autoCompact()
   用同一 provider 一次性总结（summarizer 系统提示），消息列表替换为
   [摘要 user 消息] + 保留尾缀，重试计入 MaxContextLimitRetries=5；
   Hooks.OnStatus（新）向 CLI 流输出
   `[compaction] summarized N messages; retrying`。
7. 测试：转录构建器（截断长度/工具一行/先验摘要）、cutoff 配对修复、
   端到端 scripted 上下文超限 → 摘要 → 续跑成功（3 次 provider 调用：
   失败轮/总结/压缩后轮）。全绿，全仓 gate 通过。

文档化偏差（M4 批次六）：

1. 后台压缩未移植（上游 CompactionManager 后台任务 + 80% 响应式
   触发 + proactive EWMA/semantic 模式）——headless 顺序流无后台位，
   压缩在上下文超限错误时内联执行；80% 预警触发随 TUI 批次。
2. supports_compaction 门未接（chat-completions 线路一律可压缩——
   摘要调用与普通轮同线路，无 OpenAI native compaction 分支）。
3. EMERGENCY 降级路径（payload too large 剥图、image 拒绝恢复）未
   移植（无图像工具面）。

## M4 批次七：MCP 远程传输 + OAuth（remote.rs/oauth.rs 移植）

用户验收继续 backlog 的第一项。上游 remote.rs（1057 行）+ oauth.rs
（1167 行）→ internal/mcp/remote.go + oauth.go（约 900 行）。

移植内容：

1. **streamable HTTP 线路**（remote.go）：POST Accept:
   application/json, text/event-stream；响应 JSON 或 SSE 双解析
   （增量 SSE 解析器）；`mcp-session-id` 响应头会话钉扎（0x21-0x7e
   校验）；`mcp-protocol-version` 协商标头回传；404+已有会话 →
   "session expired"（清会话，下次 Connect 重新 initialize）；202/204
   带请求 id → 干净报错；非 2xx → 状态 + 512 字节 body 摘要；
   **重定向一律拒绝**（静态头可能携带凭据，不跟随服务器选定目标）。
2. **legacy HTTP+SSE 回退**：initialize 400/404/405 → GET text/event-stream
   流，`event: endpoint` 命名 POST 端点，请求 POST、响应经后台读循环
   按 id 路由到等待方，流断开 → 全部等待方失败。
3. **静态头注入**：host/content-length/transfer-encoding/session/
   protocol 头拒收（transport 控制）；静态 Authorization 存在则跳过
   OAuth；config `headers = '{"K":"V"}'` 解析。
4. **OAuth**（oauth.go）：~/.gcode/mcp-auth.json 令牌存储（0600）；
   RFC 9728 protected-resource 元数据 → RFC 8414 authorization-server
   发现（openid-configuration 回退）；过期前 60s 自动 refresh_token
   换新并回写；`gcode mcp-login <url>`：RFC 7591 动态客户端注册 +
   PKCE S256 + 回环监听授权码交换（浏览器步骤打印 URL 手动打开）。
5. CLI 新命令 mcp-login；doctor 列出已存 OAuth 令牌。

测试（假 server 全链路）：streamable JSON/SSE 双响应、会话头钉扎
（initialize 无陈旧会话、后续请求携带）、静态头透传 + 受控头拒收、
重定向拒绝、404 会话过期、legacy SSE 回退（endpoint 事件 + 流式
应答 + 客户端断开收尾）、OAuth 发现链（9728→8414 跳转）+ refresh
换新回写 + 有效令牌短路 + 0600 权限。全绿，全仓 gate 通过。

文档化偏差（M4 批次七）：

1. 上游 remote.rs 的并发出站队列/Notify 停机/cancellation 轮询简化
   为客户端互斥串行（与 stdio Client 同锁语义；行为等价于顺序调用）。
2. oauth.rs 的 provider 路由白名单、401 自动 recover_from_unauthorized
   重试（刷新后原请求重放）简化为 401 干净报错指路 mcp-login；自动
   重放随账户池批次。
3. resource 参数（RFC 8707 resource indicator）未随 refresh/authorize
   请求发送（上游亦未发）。

## M4 批次八：文本工具调用恢复（tool_markup_recovery）

针对用户这类 OpenAI-compatible 端点的真实上游问题（jcode issue #1702）：
DeepSeek 系端点在长上下文下偶尔把工具调用信封当纯文本打印（DSML
`<｜DSML｜invoke name=…><parameter …>`、`to=functions.NAME {json}` 等
变体）。移植 response_recovery.rs + tool_markup_recovery.rs（1564 行）。

移植内容（internal/agent/recovery.go + agent.go 接线）：

1. **信封扫描**：标签正则容忍 `｜DSML｜`/`|DSML|`/`DSML `/`antml:`
   前缀与残缺（`</DSML parameter>`）、`function_calls`/`tool_calls`/
   `calls` 包装、裸 invoke/parameter 对；围栏代码块（```/~~~）与反引号
   内联引用视为文档；单个孤立标签视为散文（relevant < 2 → None）。
2. **状态机解析**：invoke 嵌套/未闭合、无名字、孤儿 parameter、未闭合
   parameter、闭合无开 → Unparseable{reason}（首个问题）；完整 invoke →
   calls + sanitized_text（信封移除、前后散文保留）。
3. **参数类型**：`string="true"` 强制字符串；无提示时 JSON 可解析保持
   类型（解析为 string 回退原始字节，`string="false"` 除外）；其余
   字节保留。
4. **to=functions.NAME {json}** 标记形式：名称字符集扫描 + 每个 `{`
   逐位 JSON 流式解码（前缀/后缀散文分离，首选后缀为空的候选）。
5. **Agent 接线**：仅当响应无结构化 tool_calls 时触发；recovered →
   `fallback_text_call_<n>_<i>` id、文本替换为 sanitized、工具照常执行
   （OnStatus 通知）；unparseable → 注入 system-reminder 要求原生化重发
   （上限 2 次，超限以原文结束回合，上游 MAX_UNPARSED_TOOL_MARKUP_NUDGES
   语义）。
6. 测试：DSML 正典 + 3 种残缺变体、参数类型五态、围栏/孤立标签跳过、
   4 类 Unparseable 原因、散文保留、to=functions 形式、agent 端到端
   （scripted 漂移 → 恢复执行 → 完成）+ nudge 两提醒后原样结束。全绿，
   全仓 gate 通过。

文档化偏差（M4 批次八）：

1. stop_reason 守卫（pause_turn 等 continuation 恢复路径）未移植——
   gcode 的 Provider 接口不暴露 stop_reason。
2. 上游的恢复计数遥测（RECOVERED_TEXT_WRAPPED_TOOL_CALLS 指标）以
   OnStatus 通知替代。

## M4 批次九：memory 工具（跨会话记忆）

移植 jcode-memory-types + jcode-base/src/memory.rs（2579 行中的存储与
检索核心）+ tool/memory.rs（802 行中的动作面子集）。

移植内容：

1. **存储**（internal/memory）：项目 `~/.gcode/memory/projects/<hash>.json`
   + 全局 `~/.gcode/memory/global.json` 两个 JSON store；Entry 字段名
   与上游 serde 输出一致（id/category/content/tags/search_text/
   created_at/updated_at/access_count/active/superseded_by），jcode
   产出的 store 文件可直接解析。
2. **remember 去重强化**（remember_in_graph 语义）：同 category +
   trim 后同内容 → access_count++ 复用原 id，否则新增。
3. **检索**：normalize_search_text 逐字移植（小写、-/_//\\.: → 空格、
   空白折叠）子串匹配 content+tags；recall=recent（updated_at 降序、
   默认 10）；format_entries_for_prompt 分节渲染
   （Corrections/Facts/Preferences/Entities/自定义按序编号）。
4. **forget/tag**：软删除（active=false）/幂等加标签（大小写不敏感
   去重）+ search_text 重算。
5. **工具面**：action remember/recall/search/list/forget/tag，输出
   字符串逐字对拍（"Remembered <category> (<scope>): … [id: …]"、
   "Recent memories:"、"Found N memories:"、"Memories (N):"、
   "Forgot:/Not found:"、"Tagged memory … with: …"、
   "No memories matching '…'"）。remember 默认 project（有工作目录），
   其余默认 all。注册面 15 → 16 工具。
6. 测试：存取/去重强化（store 文件 access_count 断言）/标签搜索/
   归一化搜索/未命中/软删后 recall/双删、作用域隔离（两项目 + 全局 +
   无工作目录默认全局）、分节渲染顺序、坏输入错误面。全绿，全仓
   gate 通过。

文档化偏差（M4 批次九）：

1. **项目 store 的哈希不同**：上游 Rust DefaultHasher（SipHash-1-3，
   不可跨实现复现）→ gcode 用 FNV-1a 64。文件格式互通（jcode 写的
   文件可读），但按路径互相发现项目 store 不成立（两实现的项目
   hash 不同）。全局 store 完全互通。
2. **侧车管线未移植**：embedding 相似度（MiniLM 384 维）、LLM 相关性
   判官、memory graph（link/related 动作）、jev/cascade 模式、后台
   maintenance——这些依赖嵌入模型与 sidecar 进程（gcode 无此基础设施），
   recall 的 mode 参数相应不支持（总是 recent 语义）。
3. trust/strength/reinforcements 字段未移植（强化语义简化为
   access_count 递增）。

## M4 批次十：账户池与轮换（M2 尾项收口）

移植 jcode-base/src/auth/account_pool.rs（562 行中的核心）。

移植内容（internal/auth/pool.go + anthropic/oauth.go 接线）：

1. **池文件**：~/.gcode/account-pool.json（members 轮换序 + excluded
   排除名单，0600）。
2. **登录清单**（OAuthLogins）：只读枚举本机存储登录——~/.codex/auth.json
   （单账号，label "codex"）+ ~/.jcode/auth.json 的 anthropic_accounts
   （多账号，label/email/expires/active 标记）；不含任何令牌材料。
3. **轮换**（NextMember/RecordRotation）：~/.gcode/account-rotation.json
   游标（last_key），next = 当前成员的后继（环绕）；无游标/未知 key
   从队首开始；会话启动时经 NextPoolMemberHook 注入 Claude 凭据链
   （account_for_route 语义：池存在时新会话取轮换成员而非 active
   标记账号）。
4. **429 分类器**（IsRateLimitError）：429/rate limit/rate_limit/
   ratelimit/too many requests——供轮换触发点使用。
5. **新命令 `gcode accounts`**：只读列出存储登录 + 池标记（*/-）+
   active/expiry 提示。
6. 测试：轮换游标（首成员/顺序/环绕/未知 key/空池）、池文件往返、
   jcode store 解析（active 标记/邮箱/过期）、Describe 标记、429
   分类。全绿，全仓 gate 通过。

文档化偏差（M4 批次十）：

1. **429 自动切换的触发点未接进请求循环**：分类器与轮换就绪，但
   adapter 层尚不消费（headless 单会话内切换会导致同一回合的凭据
   漂移；上游的切换发生在 TUI 层重试处）。随 serve/TUI 批次接线。
2. usage 探针（auth-validation.json / usage API）未移植——上游为
   TUI 展示面；`gcode accounts` 以静态清单替代。
3. apply_default_account（改写 active 标记）未移植——gcode 对用户
   的 ~/.jcode 存储保持只读，不回写。
4. TUI 账户选择器/默认路由规则表（default_route_for_key 的
   OAuth/API-key 路由区分）未移植（TUI 批次）。

至此 M2 尾项（账户池/usage 探针/目录缓存——缓存随 agentgrep 批次
已并入）全部收口。M0–M4 全部批次完成；剩余为 M5+（serve、TUI）。

## M5 批次十一：serve——harness API daemon（最小可用）

上游 serve 面为 jcode-harness-api（997 行协议类型）+ jcode-harness-api-server
（9.8k 行桥接）+ jcode-app-core/src/server（5.9 万行 daemon 主体）。
按既定策略移植**协议信封兼容的最小 daemon**（internal/server）：

1. **传输**：unix socket，路径规则对拍 sockets.rs
   （$GCODE_RUNTIME_DIR → $XDG_RUNTIME_DIR → TMPDIR/gcode-<user>），
   api.sock；陈旧 socket 检测（活 daemon ping 占位时拒绝双启）。
2. **帧协议**：换行分隔 JSON，`{"type":…,"id":N}` 请求信封，id 相关
   回包 + 无 id 的流式事件（session_id 标注）——与上游一致。
3. **请求集（8/26）**：ping→pong（capabilities+server）、hello→
   hello_ok、list_sessions（mtime 降序 + limit）、create_session、
   attach_session（未附着时从 store 加载转写）、get_history、
   send_message（经 agent.RunOnce 全轮次，流式 text_delta/
   tool_start/tool_end/tool_result + text_done + message_complete）、
   cancel（显式 unsupported 错误面）。
4. **事件名**：text_delta/text_done/tool_start/tool_end/tool_result
   与上游 ApiEvent 命名一致；message_complete 为本实现的相关性收尾
   帧（上游无对应单帧——上游由客户端按 TextDone+状态推断）。
5. **真实 e2e**：真 unix socket 客户端测试（ping/hello、
   list/create/attach/send_message 流断言/get_history、未知类型
   error 面）+ 本机真 daemon 冒烟（ping/list/create 回包逐字验证）。
6. 全仓 gate 通过。

文档化偏差（M5 批次十一）：

1. **18 个请求类型未实现**（ArchiveSession/RestoreSession/
   SetRetentionPolicy/ForkSession/TransferSession/DetachSession/
   ConfigureTools/ListTools/ToolResult/SoftInterrupt/PeekSession/
   Clear/Rewind/PermissionResponse/ListModels/GetRuntimeInfo/
   RuntimeCommand/自定义 tool 委托）——均回 error(unsupported)，
   不崩连接；随需增补。
2. 无权限审批流（PermissionDecision）与 user_response 委托；无
   presence 探测、swarm/parent_session、edit_stats；无 resume/rewind。
3. send_message 在未附着 id 时自动建会话（上游 headless 客户端
   create→send 两步）；会话内串行（handle mutex），无并发轮次。
4. ToolUseEndFor 映射为 tool_end；tool_result 以 OnToolEnd 摘要回放
   （无逐块 result 流）。

## M5 批次十二：TUI——最小交互面

上游 jcode-tui 14.6 万行；按既定拆批策略移植交互核心
（internal/tui，零第三方依赖——模块代理在本机被拦，bubbletea
不可用；手写 ANSI + termios raw mode，纯 Go、CGO_ENABLED=0）：

1. **终端**：darwin（TIOCGETA/TIOCSETA/TIOCGWINSZ）与 linux
   （TCGETS/TCSETS）build-tag 分支；alternate screen（\x1b[?1049h）、
   光标隐藏/按需显示；非 TTY stdout 拒绝启动。
2. **视图**：会话列表（mtime 列表、标题/消息数/更新时间、反色选中）
   + 聊天视图（转写尾部 + 输入行）+ 状态栏（帮助文案随视图切换）。
3. **键位**（对齐上游基础语义）：↑/↓ 或 k/j 导航、enter 开会话/
   发送、esc 返回列表、backspace 删字符、ctrl-c/ctrl-d 退出、
   ↑↓ 聊天内滚动、r 刷新会话列表。
4. **聊天**：enter 后经 appcore 组装（同 run 命令链路：
   provider/registry/系统提示词），RunOnce 全轮次（工具可用），
   转写持久化；生成中输入禁发。输入行 UTF-8 组合（多字节序列
   按字节收集后解码）。
5. **裸 `gcode`** 现在启动 TUI（原 M7 占位）；`gcode tui` 显式入口。
6. 测试：键序列解析（方向键/esc/enter/UTF-8/ctrl-c）、列表导航
   边界、渲染断言（反色选中/表头/会话行）、开会话模式迁移
   （hermetic：GCODE_HOME 隔离 + 真实 sessionstore）、输入编辑
   与空输入守卫。全仓 gate 通过。

文档化偏差（M5 批次十二）：

1. **全量重绘**（无 diff 渲染、无 ratatui 双缓冲）；长转写截尾
   显示，无分页滚动条（仅 ↑↓ 逐行回看计数，未接渲染）。
2. 无流式增量渲染（TextDelta 暂存为 "… " 行，回合结束出全文）、
   无 markdown/语法高亮、无工具调用面板、无 thinking 折叠。
3. 无会话内新建/归档/重命名、无模型切换、无账户选择器、无
   permission 提示流；生成中 esc 不可中断（提示文案说明）。
4. 每回合后全量重画，无 resize 事件监听（以 80x24 默认兜底 +
   每帧查询 winsize）。

## M5 批次十三：TUI 深化——事件循环、流式渲染、工具面板

在批次十二骨架上重构为事件驱动（internal/tui 全量重写）：

1. **事件循环**：输入 goroutine（按键→channel）+ SIGWINCH resize
   监听 + agent 回调 wake（非阻塞合并）+ 120ms ticker（生成态
   spinner 动画，braille 帧）。状态只归主循环写，回调经
   pushTranscript/wake 进入——渲染不再与 agent goroutine 竞态。
2. **流式渲染**：TextDelta 累积进 pending 行实时上屏（原批次十二
   为回合结束后一次性出全文）。
3. **工具活动面板**：OnToolStart → "⚙ <name> …"，OnToolEnd →
   "⚙ <name> ✓/✗ <摘要≤80字符>"；OnStatus 直通状态栏（压缩/重试
   提示可见）。
4. **滚动**：↑↓ 逐行、PgUp/PgDn 半屏，scrollBack 真正接入渲染
   窗口（原实现字段存在但未接线），越顶钉在首页。
5. **新建会话（n）**：列表页一键开新聊天，首条消息时落盘；表头
   显示当前 model 名。
6. **鲁棒性**：winsize 0×0（pty 刚创建/无控制终端）时兜底 80×24
   ——真实冒烟中抓到并修复。
7. **端到端验证**：本地 fake OpenAI-compatible SSE server + 真 PTY
   （script）打字→发送→流式→最终行→会话落盘，逐帧断言；单测
   覆盖流式累积、工具行、状态直通、spinner、滚动窗口/越顶钳制、
   pgup/pgdn 解析、n 键。全仓 gate 通过。

文档化偏差（M5 批次十三）：

1. 仍为全量重绘（无 diff/双缓冲）；无 markdown/语法高亮；无
   生成中 esc 中断（agent 循环无取消点）；无模型切换/账户选择器/
   permission 流。转写多行内容按单行平铺（无折叠）。

## M5 批次十四：TUI 截断修复 + 轻量 markdown 渲染

用户实测反馈（回答被截断、markdown 未渲染）：

1. **截断根因**：整条回复按单行 transcript 条目 pad/truncate 到终端
   宽度——超宽内容被切在屏幕边缘。修复：internal/tui/markdown.go
   提供转义感知的可见宽度测量（visibleLen/utf8Truncate，跳过 CSI
   序列）与按词折行（wrapLine，超长词硬切），回复在 push 时按当前
   窗口宽度折成多行（首行 "gcode › " 前缀、悬挂缩进），用户输入
   同样折行回显。pad/truncate 全部改为转义感知。
2. **markdown 子集**：fenced code（暗色 │ gutter、围栏标记消隐、
   内部不套行内样式）、# 标题加粗、-/* 与 1. 列表（• 替换 + 悬挂
   缩进）、行内 **bold**/\x1b[3m italic\x1b[0m/`code`（按物理行套用，
   样式不跨折行点）；闭合用精确的 22/23/27 复位码。
3. **收尾清理**：生成态 pending 行在回合结束后清空（否则原始
   markdown 与样式版并存）。
4. 验证：单测（折行不丢词/宽度约束、markdown 子集、ANSI 测量与
   截断不破坏序列、代码块折行、悬挂缩进）+ 真 PTY e2e（fake SSE
   服务器回 markdown 长文，逐帧断言八项：加粗/斜体/行内码/gutter/
   列表/长文折行尾部可见/无裸 **/无围栏泄漏）。全仓 gate 通过。

偏差：resize 后既有行保持推送时宽度（下一条消息按新宽度）；CJK
双宽字符按 1 列计（对齐上游 pending 改进项）；无表格/嵌套列表/
引用块/链接渲染。

## M5 批次十五：TUI 中断 + resize 重排 + CJK 宽度

1. **生成中 esc 中断**（上游 soft-interrupt 语义）：Agent.Interrupt()
   （atomic 标志）在 stream-event 边界（emit 回调首查，哨兵错误
   ErrInterrupted 沿 SSE 循环传出）与工具轮边界生效；RunOnce 以
   部分文本优雅收尾（partial 入转写、LastInterrupted 标记、无错误），
   下一回合自动复位。TUI esc → Interrupt() + "interrupting…"，
   收尾渲染 "⏹ interrupted" 标记行；转写持久化含部分回复。
2. **resize 重排**：transcript 改为双层——log[] 存原始记录
   （user/assistant/tool/plain），显示行按当前宽度推导；SIGWINCH
   触发 rebuildTranscript() 全量重折（历史会话消息同样入 log）。
3. **CJK 双宽列宽**：width.go 实现 wcwidth 子集（Han/Hangul/Kana/
   全角/CJK 标点 = 2 列，组合记号 = 0），visibleLen/wrapLine/
   utf8Truncate 全部按宽度计——中日文不再按 1 列错排。
4. 验证：agent 中断单测（部分回复 + LastInterrupted + 下回合干净）、
   TUI resize 重排单测（40→100 列行数收敛、内容无损、tool 行透传）、
   CJK 宽度/折行/截断单测；真 PTY e2e：30 块慢流（0.2s/块）中
   esc 中断——标记出现、只有部分 chunk（chunk29 不可见）、会话
   仍可用。全仓 gate 通过。

偏差：中断粒度为事件边界（非字符级即时）；resize 重排不保留
滚动位置。

## M5 批次十六：修复 nil provider 崩溃（用户实测 SIGSEGV）

用户实测 TUI 发首条消息即崩溃：

```
panic: runtime error: invalid memory address or nil pointer dereference
agent.(*Agent).RunOnce  agent.go:184   ← a.Provider.Complete
tui.ChatTurn            chat.go:88
tui.(*Model).runTurn    tui.go:456
```

**根因**：三条 agent 组装路径中，CLI 的 appcore.Assemble 正确返回错误，
而 TUI（chat.go）与 serve（server.go）把 provider 组装失败**吞掉**后
继续用 nil provider 构造 agent；首条消息进入 RunOnce 即解引用崩溃。
另有一处同类隐患：config.toml 解析失败时 LoadConfig 返回 nil cfg，
BuildProvider(nil, …) 直接解引用 cfg.Provider —— TUI 恰好在 cfgErr 后
仍调用它。

**修复（四层）**：

1. **Agent 兜底**：RunOnce 前置检查 a.Provider == nil，返回哨兵错误
   ErrNoProvider（附 "run `gcode doctor`" 提示），不进 history、不崩。
   所有宿主（TUI/serve/CLI）自动获益。
2. **TUI 不吞错**：BuildChatAgent 返回 error；provider 失败时 transcript
   照常加载历史、chatAgent 置 nil、modelErr 记录原因；enter 时状态栏
   显示 "cannot send — provider unavailable: <原因>"，不再静默无响应或
   崩溃。newChat/openSelected 同步展示该原因。
3. **配置兜底**：BuildProvider(nil) 返回 "config unavailable (fix
   config.toml, see `gcode doctor`)"；TUI 在 cfgErr 时不再调用
   BuildProvider。
4. **goroutine panic 兜底**：runTurn 增加 recover——回合 goroutine 内的
   panic 不再杀死进程（此前会跳过 Run 的 defer，把终端留在 raw mode/
   alternate screen），改为状态栏 "internal error: …" + 转写 "⚠ turn
   aborted" 行，会话仍可继续。

**验证**：

- 回归单测：agent.TestRunOnceWithoutProvider（ErrNoProvider、无 history
  污染）、tui.TestBuildChatAgentProviderFailure（chatAgent nil + cannot
  send 提示）、tui.TestRunTurnRecoversPanic（recover 后状态干净、进程存活）、
  appcore.TestBuildProviderNilConfig、server.TestServerSendMessageWithoutProvider
  （error 信封而非崩溃）。
- **对照复现**：用修复前提交建 worktree 编译，`GCODE_PROVIDER=nonexistent`
  下打出与用户完全一致的三帧栈（agent.go:184 / chat.go:88 / tui.go:456）；
  修复后同场景与 config 损坏场景均无 panic，分别显示
  `cannot send — provider unavailable: unknown provider "nonexistent"` 与
  `… parse config.toml: toml: …`，退出码 0。
- 全仓 gate（gofmt/build/vet/test）通过。

## M5 批次十七：named provider 凭据解析（用户实测 "no api key"）

用户配置 `[providers.csi] api_key_env = "CSI_API_KEY"`，但该变量未在
运行 gcode 的 shell 中导出 → provider 组装失败，会话内报
"no api key (set api_key, api_key_env, or OPENAI_API_KEY)"。

**上游契约**（jcode-provider-env / openrouter-runtime）：

- `load_named_profile_api_key`：配置了 `env_file` 时走
  `load_api_key_from_env_or_config`——**进程环境变量优先 → 配置目录
  内的 env 文件**；未配置 `env_file` 时**只看环境变量**。
- 配置文件路径 = `app_config_dir()/<env_file>`（`$JCODE_HOME/config/jcode`）。
- 值清洗 `sanitize_secret_value`：去 Unicode 隐形字符（零宽/BOM/空白）
  与一层引号；空值视为未找到。
- 名字安全校验：`api_key_env` 仅 `[A-Z0-9_]`；`env_file` 不得含路径分隔符。
- `auth = "none"` / `requires_api_key = false` → 允许无密钥（本地端点）。

**移植内容**：

1. 新包 internal/credentials：SanitizeSecret/CleanValue、IsSafeEnvKeyName、
   IsSafeEnvFileName、ConfigDir/EnvFilePaths（`$GCODE_HOME/config/gcode`，
   另容忍 `$GCODE_HOME/<file>`）、Lookup（`KEY=` / `export KEY=`、注释、
   空行）、ResolveKey（env → 文件，返回来源与已检查位置清单）、
   MissingKeyError（可操作报错）。
2. buildNamedProvider 重写：env → 文件 → inline `api_key` → OPENAI_API_KEY
   兜底；支持 `auth` = bearer/header/none、`auth_header`、`requires_api_key`、
   以及 `headers` 透传到每个请求；`auth = "header"` 缺 auth_header 明确报错。
3. 请求层：ChatCompletionsOptions 增 NoAuth/AuthHeader/Headers——无密钥
   端点不发 Authorization，header 模式按配置头名发送（不加 Bearer）。
4. doctor：逐 provider 显示密钥来源/缺失原因（
   `key ✓ from env CSI_API_KEY`、`key ✓ file …`、`key ✗ api_key_env … is unset`、
   `no key required (auth = none)`），不打印密钥本身。
5. TUI：provider 失败时把**完整原因折行进转写**（靠状态栏会被截断），
   状态栏保留一句提示；重复按 enter 不重复刷屏。
6. 验证：credentials 单测（env/文件优先序、引号与隐形字符清洗、名字安全、
   已检查位置）、appcore 六种模式单测（缺失/inline/env/文件/keyless/
   header 缺 auth_header）、wire 层三种 auth 单测（无头/自定义头/Bearer）；
   真 PTY e2e：用户同款配置 + 密钥仅存 env 文件 → 请求以
   `Bearer sk-from-file` 通过、回复正常渲染；缺密钥 → 无 panic，
   转写显示完整修复指引。

偏差：`OPENAI_API_KEY` 兜底是我们既有的便利行为（上游 named provider 无此
回退），保留但排在最后；env 文件额外容忍 `export ` 前缀；`env_file` 仅检查
`KEY=` 形式（与上游一致）。

## M5 批次十八：斜杠命令 + 模型切换

移植 jcode-tui 命令注册表的实用子集（名字/别名/帮助文案对齐
`state_ui_input_helpers::REGISTERED_COMMANDS`）：

| 命令 | 别名 | 行为 |
|---|---|---|
| `/help` | `/?` `/commands` | 命令清单 + 键位表 |
| `/model` | `/models` | 无参列出目录（当前标 `*`）；`/model <name>` 切换；`/model <N>` 按目录序号切换；无目录的 provider 提示自由切换 |
| `/compact` | — | 立即压缩上下文（复用 autoCompact 的切片与摘要），重建转写 |
| `/clear` | — | 清空会话历史（内存 + 落盘） |
| `/cls` | `/clear-view` | 只清视图，保留上下文 |
| `/sessions` | `/resume` | 列出最近会话 |
| `/cancel` | — | 中断进行中的回合 |
| `/quit` | `/exit` | 退出 |

实现要点：

1. 输入以 `/` 开头即按命令分发（`//` 开头的仍按普通消息），命令在
   **主循环**执行，可直接改模型状态；命令**在生成中也可用**
   （上游语义：`/cancel` 必须能在回合进行时生效）。
2. Agent 新增 `CompactNow()`（手动压缩，应用摘要 + 保留后缀 + 解锁工具
   快照）与 `InterruptRequested()`（供宿主/测试观察中断请求）。
3. `/model` 切换后同步更新表头 model 名并写入会话 `model` 字段落盘。
4. 命令输出分为**信息**（`pushInfo`，无前缀）与**诊断**（`pushNotice`，
   首行 `⚠`、续行缩进）——修掉了长错误逐行重复告警符的问题。
5. 测试：命令识别、别名（含大小写）、未知命令提示、模型列出/按名切换/
   按序号切换/越界/无目录提示、`/clear` 与 `/cls` 的语义差异
   （上下文与落盘历史）、`/compact` 短历史与长历史、`/cancel` 空闲与
   运行态、`/quit` 事件。真 PTY 实测 `/help` 渲染与 `/model` 切换。
   全仓 gate 通过。

偏差：未移植依赖 TUI 深度设施的其余命令（/rewind /plan /review
/agents /colors /hotkeys /voice /ssh /git /commit 系列 /splitview
/swarm 系列等），它们需要面板、编辑器或子代理编排；命令自动补全、
命令历史（↑ 召回）尚未实现。

## M5 批次十九：工具 diff 展示

移植 jcode-tui `ui_diff.rs` 的渲染语义（internal/tui/diff.go）：

1. **字符串差异**（`generate_diff_lines_from_strings`）：Myers O(ND) 最短路
   编辑脚本（纯 Go 实现，无第三方依赖）；上游前缀规则——删除行
   `{源行号}- `、新增行 `{目标行号}+ `；空白行丢弃、内容去首尾空白、
   未变更行不输出。超长输入（>4000 行）回退 delete-then-insert 脚本。
2. **补丁解析**（`collect_diff_lines`）：统一 diff 与 apply_patch 双格式；
   跳过 `diff --git`/`index`/`---`/`+++`/`@@`/`***`/`\ No newline`；识别
   `*** Add File:`/`*** Update File:`/`*** Delete File:` 与 `+++`/`---`
   的文件名并挂到该行。
3. **工具分发**：edit（old/new_string）、write（空 → content 全新增）、
   apply_patch/patch（补丁文本）、replace（gcode 自有工具，pattern/
   replacement 视作 -/+ 对）。
4. **配色**：新增 `RGB(100,200,100)`、删除 `RGB(200,100,100)`
   （与上游 diff_add_color/diff_del_color 一致），truecolor ANSI。
5. **渲染**：编辑类工具调用在 `⚙ name …` 之后内联彩色 diff 行（缩进 6 列、
   超宽折行保持配色），单次调用最多 40 行，超出显示
   `… N more diff lines`；工具结束行追加 `· 1+ 1-` 计数摘要。
6. **resize 友好**：diff 行以 `{prefix}{content}` 原文入 log（tag
   diffadd/diffdel），重排时重新着色折行，不会把 ANSI 序列截断在行中。
7. 验证：单测覆盖 Myers 脚本（前缀/顺序/未变更行省略）、空行丢弃、
   write 全新增、工具分发型、统一 diff 与 apply_patch 解析（含文件路径）、
   超大输入回退、转写渲染（红/绿配色、计数摘要）、40 行封顶；
   真 PTY e2e：让真实 edit 工具改文件，转写显示
   `1- hello world` / `1+ hello brave world` 且文件内容确已变更。

偏差：未移植 pinned diff pane（侧栏固定差异面板）、跳转/展开交互与
edit_stats 累计统计；diff 为行级（无字符级高亮）。
