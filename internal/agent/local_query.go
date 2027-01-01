package agent

import (
	"context"
	"log"
	"time"

	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

// Some filesystem calls have no context API. Send one timely response, but
// keep the worker counted until the call actually returns. Repeated timeouts
// must not create an unbounded number of detached filesystem goroutines.
func localQuery[T any](h *Handler, id string, timeout time.Duration, work func(context.Context) (T, error), reply func(T, error)) {
	var zero T
	err := h.tasks.Start(id, taskTypeLocal, func(parent context.Context) {
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		done := make(chan struct{})
		stop := context.AfterFunc(ctx, func() { defer close(done); reply(zero, ctx.Err()) })
		var value T
		err := ctx.Err()
		if err == nil {
			value, err = work(ctx)
		}
		if !stop() {
			<-done
			return
		}
		if ctx.Err() != nil {
			reply(zero, ctx.Err())
			return
		}
		reply(value, err)
	})
	if err != nil {
		reply(zero, err)
	}
}

func (h *Handler) sendLocalResponse(id, kind string, payload any) {
	resp, err := protocol.NewMessage(kind, payload)
	if err == nil {
		resp.ID = id
		err = h.sendMessage(*resp)
	}
	if err != nil {
		log.Printf("send %s failed: %v", kind, err)
	}
}

func (h *Handler) handleCollectLogsReq(msg protocol.Message) {
	req, err := protocol.ParsePayload[protocol.CollectLogsReqPayload](&msg)
	if err != nil {
		h.sendLocalResponse(msg.ID, protocol.TypeCollectLogsResp, protocol.CollectLogsRespPayload{Error: err.Error()})
		return
	}
	maxBytes := 5 * 1024 * 1024
	if req.MaxBytes > 0 && req.MaxBytes < maxBytes {
		maxBytes = req.MaxBytes
	}
	localQuery(h, msg.ID, 20*time.Second, func(ctx context.Context) (string, error) {
		if h.logFile != "" {
			return collectLogsFromFile(h.logFile, maxBytes)
		}
		return collectLogs(ctx, defaultLogFile, maxBytes)
	}, func(logs string, err error) {
		payload := protocol.CollectLogsRespPayload{Logs: logs}
		if err != nil {
			payload.Error = err.Error()
			payload.Logs = ""
		}
		h.sendLocalResponse(msg.ID, protocol.TypeCollectLogsResp, payload)
	})
}

func (h *Handler) handleDirBrowseReq(msg protocol.Message) {
	req, err := protocol.ParsePayload[protocol.DirBrowseReqPayload](&msg)
	if err != nil {
		h.sendLocalResponse(msg.ID, protocol.TypeDirBrowseResp, protocol.DirBrowseRespPayload{Error: err.Error()})
		return
	}
	if req.Depth <= 0 || req.Depth > 3 {
		req.Depth = 2
	}
	localQuery(h, msg.ID, 12*time.Second, func(context.Context) ([]protocol.DirEntry, error) {
		return h.browse("/", req.Path, req.Depth)
	}, func(entries []protocol.DirEntry, err error) {
		payload := protocol.DirBrowseRespPayload{Path: req.Path, Entries: entries}
		if err != nil {
			payload.Error = err.Error()
			payload.Entries = nil
		}
		h.sendLocalResponse(msg.ID, protocol.TypeDirBrowseResp, payload)
	})
}

func (h *Handler) handleDirSizeReq(msg protocol.Message) {
	req, err := protocol.ParsePayload[protocol.DirSizeReqPayload](&msg)
	if err != nil {
		h.sendLocalResponse(msg.ID, protocol.TypeDirSizeResp, protocol.DirSizeRespPayload{Error: err.Error()})
		return
	}
	localQuery(h, msg.ID, queryTimeout, func(context.Context) (int64, error) {
		return h.dirSizeFunc("/", req.Path)
	}, func(size int64, err error) {
		payload := protocol.DirSizeRespPayload{Path: req.Path, Size: size}
		if err != nil {
			payload.Error = err.Error()
		}
		h.sendLocalResponse(msg.ID, protocol.TypeDirSizeResp, payload)
	})
}
