package http

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const (
	documentEventPollInterval = time.Second

	documentEventHeartbeatInterval = 15 * time.Second

	documentEventName      = "document"
	documentEventHeartbeat = ": heartbeat\n\n"
)

type documentEventStream struct {
	service           documentService
	shutdown          context.Context
	pollInterval      time.Duration
	heartbeatInterval time.Duration
}

func newDocumentEventStream(service documentService, shutdown context.Context, pollInterval, heartbeatInterval time.Duration) documentEventStream {
	if shutdown == nil {
		shutdown = context.Background()
	}
	if pollInterval <= 0 {
		pollInterval = documentEventPollInterval
	}
	if heartbeatInterval <= 0 {
		heartbeatInterval = documentEventHeartbeatInterval
	}

	return documentEventStream{
		service:           service,
		shutdown:          shutdown,
		pollInterval:      pollInterval,
		heartbeatInterval: heartbeatInterval,
	}
}

type encodedDocument struct {
	id      string
	payload string
}

func (s documentEventStream) snapshot(ctx context.Context, userID uuid.UUID) (map[string]string, []encodedDocument, error) {
	listed, err := s.service.List(ctx, userID)
	if err != nil {
		return nil, nil, err
	}

	encoded := make(map[string]string, len(listed))
	ordered := make([]encodedDocument, 0, len(listed))
	for _, document := range listed {
		payload, err := json.Marshal(newDocumentView(document))
		if err != nil {
			return nil, nil, fmt.Errorf("encode document view: %w", err)
		}
		id := document.ID.String()
		text := string(payload)
		encoded[id] = text
		ordered = append(ordered, encodedDocument{id: id, payload: text})
	}

	return encoded, ordered, nil
}

func (h documentHandlers) events(c *gin.Context) {
	userID, ok := currentUserID(c)
	if !ok {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
		return
	}

	ctx, cancel := shutdownContext(c.Request.Context(), h.eventStream.shutdown)
	defer cancel()

	previous, _, err := h.eventStream.snapshot(ctx, userID)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		writeDocumentFailure(c, h.logger, err)
		return
	}

	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Status(http.StatusOK)
	c.Writer.Flush()

	poll := time.NewTicker(h.eventStream.pollInterval)
	defer poll.Stop()
	heartbeat := time.NewTicker(h.eventStream.heartbeatInterval)
	defer heartbeat.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if err := writeEventStream(c, documentEventHeartbeat); err != nil {
				return
			}
		case <-poll.C:
			current, ordered, err := h.eventStream.snapshot(ctx, userID)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				h.logger.Error("document event stream query failed", "error", loggableError(err))
				continue
			}

			for _, document := range ordered {
				if previous[document.id] == document.payload {
					continue
				}
				if err := writeEventStream(c, documentEventPayload(document.payload)); err != nil {
					return
				}
			}
			previous = current
		}
	}
}

func documentEventPayload(payload string) string {
	return "event: " + documentEventName + "\ndata: " + payload + "\n\n"
}

func writeEventStream(c *gin.Context, output string) error {
	if _, err := c.Writer.WriteString(output); err != nil {
		return err
	}
	c.Writer.Flush()

	return nil
}

func shutdownContext(request, shutdown context.Context) (context.Context, context.CancelFunc) {
	if shutdown == nil {
		shutdown = context.Background()
	}
	ctx, cancel := context.WithCancel(request)
	stop := context.AfterFunc(shutdown, cancel)

	return ctx, func() {
		stop()
		cancel()
	}
}
