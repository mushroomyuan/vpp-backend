Run()

创建 rootCtx
创建 errgroup

启动:
 ├─ grpc server
 ├─ http server
 ├─ metrics watcher
 ├─ signal watcher
 └─ worker

等待事件:

[情况A]
Ctrl+C
 -> rootCancel()

[情况B]
HTTP server error
 -> return err

[情况C]
metrics error
 -> return err

任一触发后:

egCtx.Done()
 -> shutdown goroutine 执行:

1 grpc graceful stop
2 http shutdown
3 worker drain:
   - workerCancel() 停止认领新任务
   - 在途 import job 继续跑（detached ctx），最多等 worker-shutdown-grace(默认20s)
   - 超时 → ImportWorker.Interrupt() 强制取消，job 留 running 靠 stuck 回收
   - 等 OutboxRelay 退出（避免发到已关闭的 Kafka writer）
4 flush + close Kafka publisher
5 metrics stop

最后:
eg.Wait()
return