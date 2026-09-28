# AgentMate Agent Session 数据结构设计
面向智能硬件小屏的当前状态与人工介入模型
设计说明与 JSON Schema  •  版本 1.0.0  •  2026 年 9 月
本设计定义 AgentMate 后台面向每个 Agent 会话发布的统一快照。它服务于小屏上的快速判断：Agent 当前在做什么、处于哪种工作模式、是否卡在需要用户决定的事项，以及用户能采取什么动作。推荐将可排序的 attention 项作为人机协作的核心；mode、activity、plan 与 execution 描述工作上下文，display 提供可直接呈现的压缩信息。
它不是对 Codex、Claude Code 等客户端内部状态的全量复刻。提供者差异通过归一化字段表达，无法归一化的细节留在受控的 provider 扩展中。硬件无需理解每个供应商协议，也无需从长对话中猜测是否需要用户介入。

## 设计目标

| 目标 | 设计选择 |
| --- | --- |
| 小屏优先 | display 提供短标题、短说明、图标语义、紧急度和主 attention 引用。 |
| 准确表达介入 | attention.items 是待办清单；每项含类型、优先级、是否阻塞、选项/风险、到期时间与响应。 |
| Plan 与 Work 清晰 | mode 表示规划/执行模式；plan.state 独立刻画方案选择、执行确认等阶段。 |
| 状态可组合 | activity、attention、plan、execution 是不同维度，不能挤进一个互斥总状态。 |
| 多会话可排序 | 每个 attention 项均有 0–100 优先级；会话级 priority 是当前有效待办的最高优先级。 |
| 可扩展与可互操作 | 严格定义统一字段；通过 provider.extensions 保留厂商扩展，不污染标准语义。 |


## 阅读导航
第 1–4 章说明原则、结构、状态和多会话调度；第 5 章给出典型交互流转；第 6 章给出示例快照；附录 A 为完整 JSON Schema Draft 2020-12。

## 1. 状态建模原则

### 1.1 快照表达当前工作切面
快照是后台在某一 observed_at 时刻对会话的规范化投影，包含呈现当前操作所需的信息，不承担完整事件日志、聊天记录、文件差异或资源统计的职责。后台可独立保留事件流；硬件读取快照即可重建当前屏幕。snapshot_id 标识快照版本，session.session_id 标识会话。

### 1.2 正交维度允许组合
mode 回答“Agent 按什么工作阶段运行”；activity 回答“此刻正在进行什么”；attention 回答“是否有事项需要用户处理”；plan 与 execution 分别回答计划生命周期和实际执行进度。生命周期又独立表示会话是否仍有效。一个快照可以同时是 work + running_tool + permission attention + execution running。

### 1.3 Attention 是交互事实，不是推断标签
只要 Agent 等待选择、授权、确认、补充输入或错误恢复，就创建一个 pending attention item。required 应与是否存在未解决事项一致；status 用于表达每项是否仍待处理。items 可包含多个事项，例如一个阻塞权限请求加一个非阻塞通知。硬件重点呈现最高 priority 且未解决的事项。

### 1.4 标准状态不依赖厂商术语
统一枚举关注用户可感知的语义。provider.name、raw_state 与 extensions 保留来源信息，以便诊断和未来重新映射。标准字段不可被 provider 原始值覆盖。缺少可信观测时使用 unknown 或 null，不要通过沉默推断 Agent 已完成。

### 1.5 显示字段是可重算投影
display 是针对有限像素、有限阅读时间的内容摘要；headline 建议控制在 48 字符内，compact_text 控制在 80 字符内。它可以由后台根据标准状态和本地化规则生成，不作为状态真相源。primary_attention_id 指向当前最值得展示的一项。

## 2. 顶层结构与职责

| 字段 | 职责 | 硬件使用方式 |
| --- | --- | --- |
| session | 会话身份、Agent 类型、项目标签、生命周期状态 | 区分不同会话，显示 Agent / 项目标签 |
| mode | plan / work / review / unknown 及进入时间 | 显示规划、执行或审阅阶段 |
| activity | 当前动作、简短描述、工具名、进度 | 表达 Agent 眼下在做什么 |
| attention | 是否介入、排序优先级、待办项集合 | 最高优先级事项触发提醒和交互入口 |
| plan | 规划状态、步骤、备选方案和版本 | 选择方案、审阅计划、确认执行 |
| execution | 执行状态、当前步骤、完成数、错误 | 显示执行进度与失败恢复入口 |
| display | 短文案、图标、紧急程度、主事项引用 | 无需在设备端推理即可渲染 |
| task / lifecycle | 任务目标、当前焦点、会话结束情况 | 辅助上下文及结束态表现 |
| provider | 来源和扩展信息 | 常规屏幕不直接展示 |


## 3. Plan Mode 与 Work Mode

### 3.1 Plan Mode 状态

| plan.state | 含义 | 典型 attention.kind | 屏幕建议 |
| --- | --- | --- | --- |
| drafting | Agent 正在提出或更新计划 | 无，除非出现明确问题 | 正在规划… |
| awaiting_choice | 存在多个方案，需用户选择 | plan_choice | 选择方案；突出推荐项与关键取舍 |
| ready_for_approval | 计划可执行，等待用户确认开始 | plan_approval | 计划已就绪；确认执行 / 修改 |
| approved | 用户已确认该版本计划 | 通常无 | 计划已确认，准备执行 |
| rejected | 用户拒绝计划或要求重拟 | user_input 或 clarification | 需要补充目标或重新规划 |
| superseded | 计划被更新版本取代 | 依新计划状态决定 | 只展示最新 revision |

方案选择与计划执行确认是两种不同决策，必须分别建模。plan_choice 的选项代表方案；plan_approval 的选项通常是“开始执行 / 修改计划 / 暂不执行”。若 Agent 直接生成唯一计划，也可跳过 awaiting_choice，进入 ready_for_approval。

### 3.2 Work / Execute Mode 人工介入

| attention.kind | 常见触发 | 建议字段与呈现 |
| --- | --- | --- |
| permission | 读写文件、访问网络、敏感能力需授权 | 风险级别、动作摘要、允许/拒绝选项；明确授权范围 |
| command_confirmation | 高风险或需用户确认的 shell 命令 | 命令摘要、影响范围、风险、执行/取消选项 |
| tool_confirmation | 调用外部工具或产生不可逆影响 | 工具名、目标对象、结果影响及确认选项 |
| user_input | Agent 需要普通用户补充信息 | 清楚、单一的问题；支持自由文本响应 |
| clarification | 需求歧义影响后续方案 | 少量互斥选项，允许补充说明 |
| error_resolution | 命令/工具/提供者错误需要用户决策 | 错误类别、是否可恢复、重试/跳过/停止建议 |
| resume_confirmation | 暂停后继续可能造成影响 | 恢复摘要与继续/保持暂停选项 |

attention.priority 的推荐约定：0–19 为信息提示，20–39 为低，40–59 为中，60–79 为高，80–100 为关键。permission、命令确认或阻塞错误通常应取高优先级；实际值由产品策略统一计算。blocks_agent 表示该事项未解决时是否阻止 Agent 继续推进，不能仅凭类别推断。

## 4. 多 Agent 与小屏注意力调度
硬件通常同时看到多个 session。建议后台在每个快照中分别给出 attention.priority 与 display.urgency，并在设备侧按以下稳定排序选择主卡片：
1. 先筛选 status 为 pending 或 presented 的 attention 项；已响应、已过期、已取消的事项不抢占屏幕。
1. 按 priority 降序；同优先级下 blocks_agent=true 优先，再按 created_at 升序，最后用 session_id 作为稳定排序键。
1. 若多个事项同属一个会话，只将最高优先级项设为 display.primary_attention_id；其余显示为待办数量或轮播。
1. 无待办时，选择最近有活动且生命周期为 active 的会话；显示 activity.summary 和 execution 进度。
1. ended 会话只在用户打开历史列表或短暂展示完成结果时保留；不可持续压过活动中的阻塞事项。
建议硬件按 snapshot_id 去重，仅在快照变化或提示升级时更新卡片。到期时间 expires_at 和 next_deadline_at 可用于定时清理或提醒；优先级变化应由后台明确发布新快照，而不是设备端自行猜测。

## 5. 典型状态流转

| 场景 | 状态变化 | 用户动作 / 后续 |
| --- | --- | --- |
| 规划并选择方案 | mode=plan；plan drafting → awaiting_choice；创建 plan_choice | 选择 alternative_id；记录 response；Agent 继续细化或准备执行 |
| 计划完成待确认 | plan=ready_for_approval；创建 plan_approval；activity=waiting | 确认后 plan=approved、mode=work、execution=running；修改则回到 drafting |
| 执行中请求权限 | mode=work；activity=running_tool；新增 permission，blocks_agent=true | 允许后 attention 响应、执行继续；拒绝后执行取消/改道并更新摘要 |
| 询问普通输入 | activity=waiting；新增 user_input 或 clarification | 记录文本或选项；恢复 thinking / running 状态 |
| 工具失败待恢复 | execution.state=blocked 或 failed；errors 增加；新增 error_resolution | 重试、跳过或停止；关闭事项并更新 execution 与 activity |
| 会话自然完成 | execution=succeeded；activity=completed；lifecycle=ended | 清空活跃待办；短暂显示结果，后续降为历史会话 |

事件处理建议：用户响应应先写入 attention_item.response 并将 item 标记 responded，再根据响应更新 plan / execution / activity。由此可避免界面已消除待办、底层 Agent 却仍等待的短暂不一致。对拒绝、超时、取消等路径也应显式落状态。

## 6. 典型快照示例
以下片段展示“执行计划已完成，等待用户确认开始”的快照语义。该片段用于说明字段关系；附录 Schema 定义所有允许字段和约束。

```json
{
"schema_version": "1.0.0",
"snapshot_id": "71a48ed8-2482-4d2a-9e1f-11df6630030a",
"session": {
"session_id": "sess-42",
"agent_type": "claude_code",
"agent_version": "1.2.0",
"title": "重构登录流程",
"project_name": "mobile-app",
"cwd_label": "mobile-app",
"started_at": "2026-09-27T02:10:00Z",
"status": "active",
"is_primary": true,
"source_session_id": null
},
"observed_at": "2026-09-27T02:14:12Z",
"updated_at": "2026-09-27T02:14:12Z",
"mode": {
"kind": "plan",
"since": "2026-09-27T02:10:00Z",
"label": "规划模式",
"provider_mode": "plan"
},
"activity": {
"state": "waiting",
"summary": "计划已就绪，等待你确认",
"detail": "将分三步调整登录状态管理与测试。",
"since": "2026-09-27T02:14:00Z",
"tool_name": null,
"progress_percent": null,
"estimated_remaining_seconds": null
},
"attention": {
"required": true,
"priority": 72,
"summary": "确认是否开始执行计划",
"items": [
{
"id": "att-approve-plan-r3",
"kind": "plan_approval",
"status": "pending",
"priority": 72,
"title": "确认执行计划",
"prompt": "开始按此计划修改代码吗？",
"created_at": "2026-09-27T02:14:00Z",
"updated_at": null,
"expires_at": null,
"blocks_agent": true,
"blocking_reason": "等待用户确认",
"options": [
{
"id": "start",
"label": "开始执行",
"description": null,
"recommended": true,
"consequence": "Agent 将开始修改文件并运行测试"
},
{
"id": "revise",
"label": "修改计划",
"description": "返回规划并调整方案",
"recommended": false,
"consequence": null
}
],
"default_option_id": null,
"risk_level": "medium",
"action_ref": null,
"error_ref": null,
"response": null
}
],
"next_deadline_at": null
},
"plan": {
"state": "ready_for_approval",
"revision": 3,
"summary": "调整登录状态管理并补充回归测试",
"steps": [
{
"id": "p1",
"title": "梳理现有登录状态流",
"description": null,
"status": "pending",
"risk_level": "low"
},
{
"id": "p2",
"title": "实现状态管理调整",
"description": null,
"status": "pending",
"risk_level": "medium"
},
{
"id": "p3",
"title": "补充并运行回归测试",
"description": null,
"status": "pending",
"risk_level": "low"
}
],
"alternatives": [],
"selected_alternative_id": null,
"approval_attention_id": "att-approve-plan-r3",
"updated_at": "2026-09-27T02:14:00Z"
},
"execution": {
"state": "not_started",
"current_step_id": null,
"completed_steps": 0,
"total_steps": 3,
"started_at": null,
"finished_at": null,
"last_result": null,
"errors": []
},
"display": {
"headline": "计划已就绪",
"detail": "确认后开始执行 3 步计划",
"icon": "approval",
"urgency": "high",
"show_progress": false,
"compact_text": "确认开始执行？",
"primary_attention_id": "att-approve-plan-r3",
"updated_at": "2026-09-27T02:14:12Z"
},
"lifecycle": {
"state": "active",
"ended_at": null,
"end_reason": null
},
"task": {
"goal": "重构登录流程，避免状态竞争",
"current_focus": "等待执行确认",
"user_visible_context": null
},
"provider": {
"name": "claude_code",
"raw_state": "awaiting_user_confirmation",
"capabilities": [
"plan_mode",
"tool_permission"
],
"extensions": {}
}
}
```

## 附录 A 完整 JSON Schema
Schema 使用 JSON Schema Draft 2020-12。顶层标准对象与主要子对象禁止未声明字段；厂商专属扩展仅允许放在 provider.extensions。format 校验（uuid、date-time）需要校验器启用相应格式断言。跨字段规则如 attention.required 与未解决 items 是否一致，建议由业务校验补充。

```json
{
"$schema": "https://json-schema.org/draft/2020-12/schema",
"$id": "https://agentmate.dev/schemas/agent-session-snapshot-1.0.0.json",
"title": "AgentMate Agent Session Snapshot",
"description": "面向 AgentMate 智能硬件的当前会话状态快照。描述 Agent 正在做什么、当前模式及需要人介入的事项。",
"type": "object",
"additionalProperties": false,
"required": [
"schema_version",
"snapshot_id",
"session",
"observed_at",
"mode",
"activity",
"attention",
"plan",
"execution",
"display"
],
"properties": {
"schema_version": {
"type": "string",
"const": "1.0.0"
},
"snapshot_id": {
"type": "string",
"format": "uuid"
},
"session": {
"$ref": "#/$defs/session"
},
"observed_at": {
"type": "string",
"format": "date-time"
},
"updated_at": {
"type": "string",
"format": "date-time"
},
"mode": {
"$ref": "#/$defs/mode"
},
"activity": {
"$ref": "#/$defs/activity"
},
"attention": {
"$ref": "#/$defs/attention"
},
"plan": {
"$ref": "#/$defs/plan"
},
"execution": {
"$ref": "#/$defs/execution"
},
"display": {
"$ref": "#/$defs/display"
},
"lifecycle": {
"$ref": "#/$defs/lifecycle"
},
"task": {
"$ref": "#/$defs/task"
},
"provider": {
"$ref": "#/$defs/provider"
}
},
"$defs": {
"session": {
"type": "object",
"additionalProperties": false,
"required": [
"session_id",
"agent_type",
"started_at",
"status"
],
"properties": {
"session_id": {
"type": "string",
"minLength": 1,
"maxLength": 200
},
"agent_type": {
"type": "string",
"minLength": 1,
"maxLength": 80
},
"agent_version": {
"type": [
"string",
"null"
],
"maxLength": 80
},
"title": {
"type": [
"string",
"null"
],
"maxLength": 160
},
"project_name": {
"type": [
"string",
"null"
],
"maxLength": 120
},
"cwd_label": {
"type": [
"string",
"null"
],
"maxLength": 120
},
"started_at": {
"type": "string",
"format": "date-time"
},
"status": {
"type": "string",
"enum": [
"active",
"paused",
"ended",
"unknown"
]
},
"is_primary": {
"type": "boolean"
},
"source_session_id": {
"type": [
"string",
"null"
],
"maxLength": 200
}
}
},
"mode": {
"type": "object",
"additionalProperties": false,
"required": [
"kind",
"since"
],
"properties": {
"kind": {
"type": "string",
"enum": [
"plan",
"work",
"review",
"unknown"
]
},
"since": {
"type": "string",
"format": "date-time"
},
"label": {
"type": [
"string",
"null"
],
"maxLength": 40
},
"provider_mode": {
"type": [
"string",
"null"
],
"maxLength": 80
}
}
},
"activity": {
"type": "object",
"additionalProperties": false,
"required": [
"state",
"summary",
"since"
],
"properties": {
"state": {
"type": "string",
"enum": [
"starting",
"thinking",
"planning",
"reading",
"editing",
"running_tool",
"waiting",
"paused",
"completed",
"failed",
"unknown"
]
},
"summary": {
"type": "string",
"maxLength": 240
},
"detail": {
"type": [
"string",
"null"
],
"maxLength": 500
},
"since": {
"type": "string",
"format": "date-time"
},
"tool_name": {
"type": [
"string",
"null"
],
"maxLength": 100
},
"progress_percent": {
"type": [
"integer",
"null"
],
"minimum": 0,
"maximum": 100
},
"estimated_remaining_seconds": {
"type": [
"integer",
"null"
],
"minimum": 0
}
}
},
"attention": {
"type": "object",
"additionalProperties": false,
"required": [
"required",
"priority",
"items"
],
"properties": {
"required": {
"type": "boolean"
},
"priority": {
"type": "integer",
"minimum": 0,
"maximum": 100
},
"summary": {
"type": [
"string",
"null"
],
"maxLength": 160
},
"items": {
"type": "array",
"items": {
"$ref": "#/$defs/attention_item"
},
"maxItems": 20
},
"next_deadline_at": {
"type": [
"string",
"null"
],
"format": "date-time"
}
}
},
"attention_item": {
"type": "object",
"additionalProperties": false,
"required": [
"id",
"kind",
"status",
"priority",
"title",
"created_at",
"blocks_agent"
],
"properties": {
"id": {
"type": "string",
"minLength": 1,
"maxLength": 160
},
"kind": {
"type": "string",
"enum": [
"plan_choice",
"plan_approval",
"permission",
"command_confirmation",
"tool_confirmation",
"user_input",
"clarification",
"error_resolution",
"resume_confirmation",
"other"
]
},
"status": {
"type": "string",
"enum": [
"pending",
"presented",
"responded",
"expired",
"cancelled"
]
},
"priority": {
"type": "integer",
"minimum": 0,
"maximum": 100
},
"title": {
"type": "string",
"minLength": 1,
"maxLength": 120
},
"prompt": {
"type": [
"string",
"null"
],
"maxLength": 1000
},
"created_at": {
"type": "string",
"format": "date-time"
},
"updated_at": {
"type": [
"string",
"null"
],
"format": "date-time"
},
"expires_at": {
"type": [
"string",
"null"
],
"format": "date-time"
},
"blocks_agent": {
"type": "boolean"
},
"blocking_reason": {
"type": [
"string",
"null"
],
"maxLength": 160
},
"options": {
"type": "array",
"items": {
"$ref": "#/$defs/choice_option"
},
"maxItems": 10
},
"default_option_id": {
"type": [
"string",
"null"
],
"maxLength": 80
},
"risk_level": {
"type": [
"string",
"null"
],
"enum": [
"low",
"medium",
"high",
"critical",
null
]
},
"action_ref": {
"type": [
"string",
"null"
],
"maxLength": 200
},
"error_ref": {
"type": [
"string",
"null"
],
"maxLength": 160
},
"response": {
"$ref": "#/$defs/attention_response"
}
}
},
"choice_option": {
"type": "object",
"additionalProperties": false,
"required": [
"id",
"label"
],
"properties": {
"id": {
"type": "string",
"minLength": 1,
"maxLength": 80
},
"label": {
"type": "string",
"minLength": 1,
"maxLength": 100
},
"description": {
"type": [
"string",
"null"
],
"maxLength": 300
},
"recommended": {
"type": "boolean"
},
"consequence": {
"type": [
"string",
"null"
],
"maxLength": 240
}
}
},
"attention_response": {
"type": [
"object",
"null"
],
"additionalProperties": false,
"required": [
"responded_at",
"choice_id"
],
"properties": {
"responded_at": {
"type": "string",
"format": "date-time"
},
"choice_id": {
"type": [
"string",
"null"
],
"maxLength": 80
},
"text": {
"type": [
"string",
"null"
],
"maxLength": 1000
},
"actor": {
"type": "string",
"enum": [
"user",
"system",
"timeout"
]
}
}
},
"plan": {
"type": "object",
"additionalProperties": false,
"required": [
"state",
"revision",
"steps"
],
"properties": {
"state": {
"type": "string",
"enum": [
"not_applicable",
"drafting",
"awaiting_choice",
"ready_for_approval",
"approved",
"rejected",
"superseded"
]
},
"revision": {
"type": "integer",
"minimum": 0
},
"summary": {
"type": [
"string",
"null"
],
"maxLength": 500
},
"steps": {
"type": "array",
"items": {
"$ref": "#/$defs/plan_step"
},
"maxItems": 30
},
"alternatives": {
"type": "array",
"items": {
"$ref": "#/$defs/plan_alternative"
},
"maxItems": 10
},
"selected_alternative_id": {
"type": [
"string",
"null"
],
"maxLength": 80
},
"approval_attention_id": {
"type": [
"string",
"null"
],
"maxLength": 160
},
"updated_at": {
"type": [
"string",
"null"
],
"format": "date-time"
}
}
},
"plan_step": {
"type": "object",
"additionalProperties": false,
"required": [
"id",
"title",
"status"
],
"properties": {
"id": {
"type": "string",
"minLength": 1,
"maxLength": 80
},
"title": {
"type": "string",
"minLength": 1,
"maxLength": 160
},
"description": {
"type": [
"string",
"null"
],
"maxLength": 500
},
"status": {
"type": "string",
"enum": [
"pending",
"in_progress",
"done",
"skipped",
"blocked"
]
},
"risk_level": {
"type": [
"string",
"null"
],
"enum": [
"low",
"medium",
"high",
"critical",
null
]
}
}
},
"plan_alternative": {
"type": "object",
"additionalProperties": false,
"required": [
"id",
"title",
"description"
],
"properties": {
"id": {
"type": "string",
"minLength": 1,
"maxLength": 80
},
"title": {
"type": "string",
"minLength": 1,
"maxLength": 120
},
"description": {
"type": "string",
"maxLength": 500
},
"recommended": {
"type": "boolean"
},
"tradeoffs": {
"type": "array",
"items": {
"type": "string",
"maxLength": 240
},
"maxItems": 5
}
}
},
"execution": {
"type": "object",
"additionalProperties": false,
"required": [
"state",
"current_step_id",
"completed_steps",
"total_steps"
],
"properties": {
"state": {
"type": "string",
"enum": [
"not_started",
"running",
"blocked",
"paused",
"succeeded",
"failed",
"cancelled"
]
},
"current_step_id": {
"type": [
"string",
"null"
],
"maxLength": 80
},
"completed_steps": {
"type": "integer",
"minimum": 0
},
"total_steps": {
"type": [
"integer",
"null"
],
"minimum": 0
},
"started_at": {
"type": [
"string",
"null"
],
"format": "date-time"
},
"finished_at": {
"type": [
"string",
"null"
],
"format": "date-time"
},
"last_result": {
"type": [
"string",
"null"
],
"maxLength": 500
},
"errors": {
"type": "array",
"items": {
"$ref": "#/$defs/execution_error"
},
"maxItems": 10
}
}
},
"execution_error": {
"type": "object",
"additionalProperties": false,
"required": [
"id",
"category",
"message",
"occurred_at",
"recoverable"
],
"properties": {
"id": {
"type": "string",
"minLength": 1,
"maxLength": 100
},
"category": {
"type": "string",
"enum": [
"tool_failure",
"command_failure",
"timeout",
"provider_error",
"context_error",
"unknown"
]
},
"message": {
"type": "string",
"maxLength": 500
},
"occurred_at": {
"type": "string",
"format": "date-time"
},
"recoverable": {
"type": "boolean"
},
"suggested_actions": {
"type": "array",
"items": {
"type": "string",
"maxLength": 120
},
"maxItems": 5
},
"attention_id": {
"type": [
"string",
"null"
],
"maxLength": 160
}
}
},
"display": {
"type": "object",
"additionalProperties": false,
"required": [
"headline",
"detail",
"icon",
"urgency",
"show_progress",
"compact_text"
],
"properties": {
"headline": {
"type": "string",
"maxLength": 48
},
"detail": {
"type": [
"string",
"null"
],
"maxLength": 100
},
"icon": {
"type": "string",
"enum": [
"idle",
"thinking",
"plan",
"tool",
"approval",
"question",
"warning",
"error",
"done",
"unknown"
]
},
"urgency": {
"type": "string",
"enum": [
"none",
"low",
"medium",
"high",
"critical"
]
},
"show_progress": {
"type": "boolean"
},
"compact_text": {
"type": "string",
"maxLength": 80
},
"primary_attention_id": {
"type": [
"string",
"null"
],
"maxLength": 160
},
"updated_at": {
"type": [
"string",
"null"
],
"format": "date-time"
}
}
},
"lifecycle": {
"type": "object",
"additionalProperties": false,
"required": [
"state"
],
"properties": {
"state": {
"type": "string",
"enum": [
"starting",
"active",
"paused",
"ended",
"unknown"
]
},
"ended_at": {
"type": [
"string",
"null"
],
"format": "date-time"
},
"end_reason": {
"type": [
"string",
"null"
],
"enum": [
"completed",
"user_stopped",
"agent_stopped",
"crashed",
"unknown",
null
]
}
}
},
"task": {
"type": "object",
"additionalProperties": false,
"required": [
"goal"
],
"properties": {
"goal": {
"type": [
"string",
"null"
],
"maxLength": 300
},
"current_focus": {
"type": [
"string",
"null"
],
"maxLength": 240
},
"user_visible_context": {
"type": [
"string",
"null"
],
"maxLength": 300
}
}
},
"provider": {
"type": "object",
"additionalProperties": false,
"required": [
"name",
"raw_state"
],
"properties": {
"name": {
"type": "string",
"maxLength": 80
},
"raw_state": {
"type": [
"string",
"null"
],
"maxLength": 120
},
"capabilities": {
"type": "array",
"items": {
"type": "string",
"maxLength": 80
},
"maxItems": 30
},
"extensions": {
"type": "object",
"additionalProperties": true
}
}
}
}
}
```
