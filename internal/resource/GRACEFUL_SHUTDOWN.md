# Resource 服务优雅关停设计说明

> 对应代码：`internal/resource/lifecycle.go`（`(*preparedServer).Run()` 与各关停步骤；
> wiring 在 `server.go`）。
> 本文解释关停编排里用到的 Go 原语（channel close、errgroup、context 树）、
> 各 goroutine 的分工，以及"为什么有些关停动作在 shutdown coordinator 里、有些不在"。

---

## 1. 一句话总览

`Run()` 同时跑三类角色：

| 角色 | 包含什么 | 谁来等它退出 |
|---|---|---|
| **被监督的服务**（errgroup 成员） | gRPC、HTTP、metrics 错误监视、信号监视、authz syncer | `eg.Wait()` |
| **后台 worker**（不进 errgroup） | ImportWorker、OutboxRelay | 各自的 `done` channel |
| **关停协调器**（shutdown coordinator） | 收到关停触发后按顺序执行清理动作 | `shutdownDone` channel |

整个设计的核心矛盾是：**关停动作（GracefulStop、Shutdown 等）必须执行，被监督的服务才会退出；而 `eg.Wait()` 又要等这些服务退出后才返回**。所以不能串行写（`eg.Wait()` 之后再做清理会永远等下去），必须让一个独立的 goroutine 并发地执行清理——这就是 shutdown coordinator 存在的唯一理由。

---

## 2. 三个 Go 原语

### 2.1 channel 的 close 语义

```go
relayDone := make(chan struct{})
go func() {
    defer close(relayDone)          // goroutine 返回时 close
    s.app.Workers.OutboxRelay.Start(workerCtx)
}()
```

对一个 `chan struct{}` 调用 `close(ch)` 的效果：**所有正在 `<-ch` 阻塞的接收方立即被唤醒**，拿到零值。可以理解为"广播一个一次性的完成信号"，而且：

- 用 `defer close(...)` 保证无论 goroutine 以什么路径返回，信号一定会发出；
- `close` 后的 channel 可以无限次接收（都立即返回），所以多个等待方、重复等待都安全；
- 相比 `ch <- struct{}{}` 的好处：不怕发送时没有接收方而阻塞，也不怕多等一次。

本文件里所有 `xxxDone` channel（`workerDone` / `relayDone` / `shutdownDone`）都是这个用法——**只用作"完成信号"，不传输数据**。

### 2.2 errgroup 是什么

`golang.org/x/sync/errgroup` 是一个"带错误传播的 WaitGroup"：

```go
eg, egCtx := errgroup.WithContext(rootCtx)
eg.Go(func() error { ... })   // 启动一个被监督的 goroutine
err := eg.Wait()              // 阻塞，直到所有 eg.Go 的 goroutine 都返回
```

两个关键性质：

1. **任何一个成员返回非 nil 错误，`egCtx` 立即被取消**（`WithContext` 提供的能力），其余成员可以通过监听 `egCtx.Done()` 感知"出事了，该收摊了"；`eg.Wait()` 返回第一个错误。
2. `eg.Wait()` 会等**所有**成员返回，不只是出错那个。

### 2.3 context 树（取消信号从哪来）

```
rootCtx ─── 取消源：信号监视器收到 SIGINT/SIGTERM → rootCancel()
│
├── workerCtx ─── 取消源：rootCancel() 级联；或协调器显式 workerCancel()
│   │               作用：只停止 ImportWorker/OutboxRelay 的「认领新任务」
│   │
│   └── execCtx ─── = WithCancel(WithoutCancel(workerCtx))
│                     与 workerCtx 的取消【断开】，在途任务不受影响
│                     取消源：① 任务跑完后的 defer 清理（无副作用）
│                            ② grace 超时后协调器调 Interrupt()
│
└── egCtx ─── 取消源：rootCancel() 级联；或任一 errgroup 成员返回错误
                  作用：通知所有 errgroup 成员"该退出了"
```

注意 `rootCancel()` 一调，`workerCtx` 和 `egCtx` **同时**被取消——所以信号到达的瞬间，"停止接新活"和"开始关停流程"是同时被触发的，后面的顺序控制全靠协调器里的代码保证。

---

## 3. 各 goroutine 的分工

### 3.1 errgroup 成员（5 个）

| 成员 | 干什么 | 什么时候返回 |
|---|---|---|
| gRPC server | `grpcSrv.Serve(lis)` | 协调器调 `GracefulStop()` 后返回 nil；监听/服务出错返回 error |
| HTTP server | `httpSrv.ListenAndServe()` | 协调器调 `Shutdown()` 后返回 `ErrServerClosed`（被吞掉视为 nil） |
| metrics 错误监视 | `select` 等 metrics server 的 error channel 或 `egCtx.Done()` | metrics 出错（传播错误）或 egCtx 取消（干净退出） |
| 信号监视 | `signal.Notify` 等 SIGINT/SIGTERM | 收到信号 → **调 `rootCancel()`** → 返回 nil；或 egCtx 取消 |
| authz syncer（可选） | 启动时注册权限目录，然后跑策略同步循环 | egCtx 取消后返回 |

这些成员的共同点：**是"长跑服务"，自己不会主动停，需要别人来停它**。

### 3.2 后台 worker（不进 errgroup）

ImportWorker 和 OutboxRelay 故意不放 errgroup，原因有二：

1. 它们的"错误"（认领失败、发布失败）是**可重试的日常**，不应该像 server 崩溃那样触发整个进程关停；
2. 它们的停机语义和 server 不同——server 是"被要求停就得停"，worker 是"先停止认领，在途任务给宽限期跑完"。这套等待逻辑放在协调器里用 `workerDone` channel 编排，比塞进 errgroup 的"一刀切取消"更精确。

### 3.3 关停协调器（shutdown coordinator）

```go
shutdownDone := make(chan struct{})
go func() {
    defer close(shutdownDone)
    <-egCtx.Done()        // 等"关停触发"（信号 或 某成员报错）
    // …按顺序执行清理动作…
}()
```

它是**唯一执行清理动作的地方**，与 `eg.Wait()` 并发运行。这就是"有些关停在 coordinator 里、有些不在"的答案：

- **在 coordinator 里的**：对所有组件的**主动停止动作**——`GracefulStop()`、`httpSrv.Shutdown()`、`workerCancel()`、等 worker 排空、`Interrupt()`、等 relay 退出、`eventPublisher.Close()`、`metricsCancel()`。
- **不在 coordinator 里的（在 errgroup 里的）**：**被动等待退出的逻辑**——各 server 的 `Serve`/`ListenAndServe` 本身就阻塞在自己的 goroutine 里，它们收到协调器的停止指令后自行返回，由 `eg.Wait()` 统一收尸。

一句话：**coordinator 负责"动手停"，errgroup 负责"等着收"**。两者并发，缺一不可。

---

## 4. 完整时序（以 SIGTERM 为例）

```mermaid
sequenceDiagram
    participant OS as 操作系统
    participant SW as 信号监视器<br/>(errgroup 成员)
    participant CO as 关停协调器<br/>(独立 goroutine)
    participant SV as gRPC/HTTP<br/>(errgroup 成员)
    participant WK as ImportWorker
    participant RL as OutboxRelay
    participant MW as Run() 主流程<br/>(eg.Wait)

    OS->>SW: SIGTERM
    SW->>SW: rootCancel()（workerCtx/egCtx 级联取消）
    SW-->>MW: 返回 nil

    Note over CO: <-egCtx.Done() 被唤醒
    CO->>SV: ① grpcSrv.GracefulStop()<br/>httpSrv.Shutdown(30s ctx)
    SV-->>MW: Serve/ListenAndServe 返回
    CO->>WK: ② workerCancel()（停止认领新任务）

    alt 在途任务在 grace(默认20s) 内完成
        WK-->>CO: close(workerDone)
    else grace 超时或 30s 总 deadline 先到
        CO->>WK: Interrupt()（取消 execCtx）
        Note over WK: GORM 调用立即报错<br/>job 留 running，重启后 stuck 回收
        WK-->>CO: close(workerDone)（兜底再等 5s）
    end

    RL-->>CO: close(relayDone)（relay 早已因 workerCtx 取消而停）
    CO->>CO: ③ eventPublisher.Close()（flush Kafka）
    CO->>CO: ④ metricsCancel()
    CO-->>MW: close(shutdownDone)

    MW->>MW: eg.Wait() 返回 → <-shutdownDone → "server exited cleanly"
```

关键点：

- **eg.Wait() 与协调器是并发进行的**。eg.Wait() 不需要等协调器，它只等 errgroup 成员；成员能退出是因为协调器在停它们。最后再用 `<-shutdownDone` 确保协调器的清理动作全部做完才退出进程。
- 错误路径（比如 HTTP server 自己崩了）走完全相同的流程：成员返回 error → egCtx 取消 → 协调器被唤醒做同样的清理 → `eg.Wait()` 返回那个 error。

---

## 5. 常见问题

**Q：`defer close(relayDone)` 是"发送消息"吗？**

不是发送，是**关闭**。关闭一个 channel 会让所有阻塞在 `<-relayDone` 的接收方立刻返回（拿到零值），效果上等价于"广播完成信号"，且不怕重复接收、不怕没人接收。本设计里所有 `xxxDone` 都只传信号不传数据。

**Q：为什么不把 worker 也放进 errgroup，统一 `eg.Wait()`？**

两个原因：① worker 的日常错误（DB 抖动导致认领失败等）不该触发进程级关停；② errgroup 的取消是"一刀切"，而 worker 需要"先停止认领、在途任务给宽限、超时才 Interrupt"的三段式语义，这段编排写在协调器里最自然。

**Q：`worker-shutdown-grace`（20s）和 30s 总 deadline 什么关系？**

30s 是协调器的 `shutdownCtx`，覆盖全部 4 步；grace 是第 2 步里专门给在途 import 任务的子预算。设计上 grace 必须小于 30s，否则 Kafka flush 会没时间。两个等待条件是 `select` 并列的，谁先到谁赢。

**Q：重复 cancel 会不会有问题？**

不会。`context.CancelFunc` 是幂等的，调多次安全。所以信号监视器的 `rootCancel()` 和协调器的 `workerCancel()` 可以重叠调用。

**Q：被 Interrupt 的任务会丢吗？**

不会。Interrupt 取消的是 executor 的执行 ctx，当前分片写入失败，job 的最终状态 Save 也因 ctx 取消而写不进去，job 停留在 `running`。重启后（或其它副本）`ClaimPendingJob` 会把超过 `job-stuck-timeout`（默认 10m）未更新的 `running` job 当作崩溃残留重新认领，执行器按分片补偿设计可安全重跑。

---

## 6. 相关配置

| 配置项（`config/resource.yaml` → `resource.*`） | 默认 | 作用 |
|---|---|---|
| `worker-poll-interval` | 5s | ImportWorker 认领任务的轮询间隔 |
| `worker-shutdown-grace` | 20s | 停机时等在途 import 任务完成的最长时间，超时 `Interrupt()` |
| `job-stuck-timeout` | 10m | `running` 任务沉默超过该时长被视为崩溃残留，可被回收重领 |
| `outbox-poll-interval` / `outbox-batch-size` | 1s / 100 | OutboxRelay 轮询间隔与单批大小 |

30s 总 deadline 目前硬编码在 `server.go` 的 `context.WithTimeout(context.Background(), 30*time.Second)`。
