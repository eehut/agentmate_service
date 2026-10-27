# Session 状态转换

本文描述服务侧 `service.Manager` 中单个 session 的状态。状态值通过 HTTP API 的 `state` 字段输出；一次任务的最近结果另外保存在 `last_task`，不会因为展示状态回到 `ready` 而清除。

## 状态与含义

| 状态 | 含义 | 进入方式 |
| --- | --- | --- |
| `initializing` | 新会话尚未完成首条事件的处理 | 创建 session 时的初始值；通常不会成为稳定的对外状态 |
| `ready` | 会话可接收下一轮任务 | `started`；任务结果展示超时 |
| `working` | 正在执行任务 | `working` 事件 |
| `thinking` | 预留的工作中特殊状态 | 当前没有对应事件，provider 暂不产生；若将来使用，按工作态参与活跃计时和超时检查 |
| `waiting_for_input` | 等待用户输入 | `waiting_for_input` 事件；当前 provider hook 不直接产生 |
| `permission_required` | 等待授权 | `permission_required` 事件 |
| `task_success` | 最近一轮任务完成，短暂展示结果 | `completed` 事件 |
| `task_canceled` | 最近一轮任务取消，短暂展示结果 | `cancelled` 事件 |
| `task_failed` | 最近一轮任务失败，短暂展示结果 | `failed` 事件 |
| `stale` | 工作态长时间没有新事件 | `working` 或 `thinking` 超时 |
| `ended` | 会话已结束 | `ended` 事件，或已关联的 CLI 进程退出 |
| `offline` | 预留的离线状态 | 当前有效事件和超时流程均不会进入该状态 |

## 状态转换图

图中绘出常见任务路径。结果事件和 `ended` 的来源不限于图中的 `working`：通过下文守卫的有效事件可以从**任何未结束状态**转换到相应目标。箭头上的名称是服务接收的事件名；「60 秒」「空闲超时」和「进程退出」由定时扫描触发。

```mermaid
stateDiagram-v2
    [*] --> initializing: 首次事件创建
    initializing --> ready: started
    ready --> working: working
    working --> waiting_for_input: waiting_for_input
    working --> permission_required: permission_required
    waiting_for_input --> working: working
    permission_required --> working: working
    working --> stale: 空闲超时
    thinking --> stale: 空闲超时
    stale --> working: working
    working --> task_success: completed
    working --> task_canceled: cancelled
    working --> task_failed: failed
    task_success --> task_canceled: 同一 turn 的取消纠正
    task_success --> task_failed: 同一 turn 的失败纠正
    task_success --> ready: 展示约 60 秒
    task_canceled --> ready: 展示约 60 秒
    task_failed --> ready: 展示约 60 秒
    task_success --> working: 下一 turn 的 working
    task_canceled --> working: 下一 turn 的 working
    task_failed --> working: 下一 turn 的 working
    ready --> ended: ended 或进程退出
    ended --> ready: 新的 started
```

`thinking` 是预留状态，图中只画出它已有的超时出口；`offline` 没有当前可达的转换。图中的 `ended` 记录仍保留在内存里。对既有会话，普通 `started` 转为 `ready`，但 `payload.source` 为 `compact` 的 `started` 保持原状态并清除 context 读数。

## 事件处理规则

通过校验和 turn 守卫后，事件按下表更新状态，通常与转换前状态无关：

| 事件 | 目标状态 | 附加行为 |
| --- | --- | --- |
| `started` | `ready` | 清除 context 读数；已有会话的 compact 事件例外，保持原状态 |
| `working` | `working` | 进入或恢复工作态；从 `stale` 恢复时保留已累计的任务时长 |
| `waiting_for_input` | `waiting_for_input` | 属于活跃任务状态 |
| `permission_required` | `permission_required` | 属于活跃任务状态 |
| `completed` | `task_success` | 更新 `last_task.status=completed` 并开始结果展示计时 |
| `cancelled` | `task_canceled` | 更新 `last_task.status=cancelled` 并开始结果展示计时 |
| `failed` | `task_failed` | 更新 `last_task.status=failed` 并开始结果展示计时 |
| `heartbeat` | 保持原状态 | 刷新最近事件时间，不延长结果展示计时 |
| `ended` | `ended` | 清除 context 读数；保留 `last_task` |

`last_task` 还包含可选的 `turn_id`、结束时间和消息。开始下一轮任务、进入 `ready` 或 `ended` 都不会清除它；下一次被接受的任务结果才会替换它。`thinking` 目前不是合法的输入事件，不能通过上报 `event=thinking` 进入。`UpdateContext` 只更新 context 读数，不改变状态。

### Claude Code 工具授权后的状态延迟

Claude Code 的 `PermissionRequest` 在准备询问工具授权时触发，但原生授权弹窗在用户批准或手动拒绝后没有对应的结果 hook；`PreToolUse` 发生在授权之前，不能用来判断授权已通过。AgentMate 收到授权请求后进入 `permission_required`，并忽略同一次工具调用迟到的 `PreToolUse`，避免过早恢复 `working`。用户批准后，状态通常要等该工具成功执行并发出 `PostToolUse` 才恢复；工具运行较久时，面板和设备会继续显示等待授权。手动拒绝没有对应的结束事件，状态可能要等后续可判别的工具或任务事件才更新。此延迟只影响状态显示，不影响 Claude Code 的授权和工具执行。

这是原生 hook 可观测性的限制，不能靠等待超时准确判断用户是否已授权。AgentMate 的 Claude status-line 只转发上下文占用，也不提供授权结果。若要在批准或拒绝的瞬间准确更新，需要 Claude Code 提供相应事件，或由 AgentMate 接管授权决策流程。参见 [Claude Code hooks 参考](https://code.claude.com/docs/en/hooks) 与 [status-line 数据说明](https://code.claude.com/docs/en/statusline)。

## 定时与进程检查

- 结果展示从**服务接收** `completed`、`cancelled` 或 `failed` 的时刻开始计时，满 60 秒后转为 `ready`。事件自带的时间戳用于任务结束时间，不会缩短展示窗口。新任务或其他通过守卫的事件可提前改变状态；心跳和 context 更新不会重置计时。
- `working`、`thinking` 在最近事件后超过 `-session-timeout` 指定的时长时转为 `stale`；默认时长为 5 分钟。`ready`、等待用户操作的状态和任务结果状态不走这个超时分支。
- 已关联的 CLI 进程被确认退出时，任何未结束状态都会转为 `ended`，优先于同轮扫描中的其他超时。进程检查出错时不会据此结束会话。
- daemon 每 5 秒扫描一次，因此实际观察到的超时转换可能比阈值晚数秒。所有状态仅保存在服务内存中，daemon 重启后不恢复旧会话。

## Turn 与迟到事件守卫

1. 带 `turn_id` 的任务结果若属于旧 turn，会被忽略。已结束 turn 的后续工作事件也会被忽略，避免迟到的工具事件重新打开任务。
2. 同一最新 turn 的 `completed` 可以被后来的 `cancelled` 或 `failed` 纠正；纠正后更新 `last_task`，并从纠正事件的接收时刻重新计算 60 秒。其他已关闭 turn 的结果不会反复改写状态。
3. Claude Code hook 不带 `turn_id` 时，服务以 `UserPromptSubmit`（或该会话首个事件）为边界合成 turn，使迟到的子代理工具事件同样受守卫约束。
4. `ended` 后接受新的 `started`。Codex 复用共享 app-server 中已加载的 thread 时，可能没有新的 `SessionStart`；此时新的 `UserPromptSubmit` 或运行时 turn 启动可以恢复会话，但必须确认 turn 不同于旧 turn、未关闭、开始于结束记录之后，旧 CLI 已退出且新的 CLI 进程身份有效并存活。无法验证或目录匹配有歧义时保持 `ended`。旧 CLI 的最后一个 turn 在结束时关闭，恢复后迟到的旧工具事件仍被忽略。没有 `turn_id` 的事件不能通过这条恢复路径。

Codex runtime monitor 会订阅已知且仍加载的 thread，包括 `ended` 记录。对状态为 `active` 的结束记录，仅查询最新一个 turn 的 ID、状态和开始时间（`itemsView=notLoaded`，不读取对话或工具内容），再交由上述守卫确认恢复。旧版 app-server 不支持此查询时，仍可由下一次 prompt hook 或 `turn/started` 通知恢复。普通 runtime 状态及旧的任务结果不会重新激活会话。

以上是服务内存状态机。设备投影会按槽位优先级选取 session；旧版 v1.0 固件收到的 `task_*` 状态会兼容映射为 `ready`，`thinking` 会映射为 `working`。v1.1 及更新固件收到原始状态值。
