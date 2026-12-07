package rgbridge

import (
	"errors"
	"fmt"
	"sync"

	"github.com/AlexxIT/go2rtc/internal/streams"
)

// PushHandle 是一次进行中的推流。
//
// go2rtc 自带的 Publish 只负责「推上去并无限重试」，没有停止入口——
// 界面上点「停止推流」就只能重启整个进程。这里把 publish 的消费者
// 拿到手里，Stop 时先摘掉消费者再关连接，正在看的 RTSP 观众不受影响。
type PushHandle struct {
	stop func()
	done chan struct{}
	once sync.Once
}

// Stop 停止推流。可重复调用。
func (h *PushHandle) Stop() {
	if h == nil || h.stop == nil {
		return
	}
	h.once.Do(h.stop)
}

// Done 在推流连接结束（对端断开、鉴权失败等）时关闭。
// 调用 Stop 之后也会关闭，调用方据此区分「自己停的」和「被断开的」。
func (h *PushHandle) Done() <-chan struct{} {
	return h.done
}

// Publish 把已注册的流推送到 dst，支持 rtmp:// rtmps:// rtsp:// 等
// go2rtc 有 consumer 实现的协议。
//
// 与 streams.Publish 的差别：不内置重试，由调用方在 Done 关闭后重建，
// 这样才能把每次尝试的错误回显到界面上。
func Publish(name, dst string) (*PushHandle, error) {
	if !Running() {
		return nil, errors.New("go2rtc 未启动")
	}
	if name == "" || dst == "" {
		return nil, errors.New("流名称与推流地址不能为空")
	}
	stream := streams.Get(name)
	if stream == nil {
		return nil, fmt.Errorf("go2rtc 中没有流 %q（先启用该流再推流）", name)
	}
	if err := streams.Validate(dst); err != nil {
		return nil, fmt.Errorf("推流地址不可用: %w", err)
	}
	cons, run, err := streams.GetConsumer(dst)
	if err != nil {
		return nil, err
	}
	// AddConsumer 会同步拉起源（和目插件按需启动），可能耗时几秒，
	// 所以调用方应放在自己的 goroutine 里。
	if err := stream.AddConsumer(cons); err != nil {
		_ = cons.Stop()
		return nil, err
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		run()
		stream.RemoveConsumer(cons)
	}()

	return &PushHandle{
		done: done,
		stop: func() {
			stream.RemoveConsumer(cons)
			_ = cons.Stop()
		},
	}, nil
}
