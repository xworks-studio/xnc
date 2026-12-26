// stats.go — 10s 周期统计上报（使用 Hub 单调字节计数器防止 host 断连下溢）。
package main

import (
	"sync"
	"time"

	"xnc/proto"
	"xnc/rtv"
)

type statsReporter struct {
	srv        *rtv.Server
	sessRouter *sessionRouter
	send       func(proto.RelayStats)
	stopF      chan struct{}
	once       sync.Once
}

func newStatsReporter(srv *rtv.Server, sessRouter *sessionRouter, send func(proto.RelayStats)) *statsReporter {
	r := &statsReporter{srv: srv, sessRouter: sessRouter, send: send, stopF: make(chan struct{})}
	go r.loop()
	return r
}

func (r *statsReporter) loop() {
	var lastRx, lastTx uint64
	last := time.Now()
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-r.stopF:
			return
		case now := <-t.C:
			st := r.srv.Hub.Stats()
			secs := now.Sub(last).Seconds()
			if secs <= 0 {
				secs = 10
			}
			var deltaRx, deltaTx uint64
			if st.RxBytes >= lastRx {
				deltaRx = st.RxBytes - lastRx
			}
			if st.TxBytes >= lastTx {
				deltaTx = st.TxBytes - lastTx
			}
			active := make([]string, 0)
			for sid := range r.srv.Hub.ActiveSessions() {
				active = append(active, sid)
			}
			if r.sessRouter != nil {
				active = append(active, r.sessRouter.ActiveSids()...)
			}
			r.send(proto.RelayStats{
				Sessions:   st.Hosts,
				Viewers:    st.Viewers,
				MbpsIn:     float64(deltaRx) * 8 / secs / 1e6,
				MbpsOut:    float64(deltaTx) * 8 / secs / 1e6,
				ActiveSids: active,
			})
			lastRx, lastTx, last = st.RxBytes, st.TxBytes, now
		}
	}
}

func (r *statsReporter) stop() { r.once.Do(func() { close(r.stopF) }) }
