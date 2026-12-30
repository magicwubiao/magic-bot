package gateway

import (
	"context"
	"log/slog"
	"strconv"
)

// StartStream implements Streamer. It returns ok=false when streaming is disabled.
func (t *Telegram) StartStream(_ context.Context, channelID string) (StreamSink, bool) {
	if !t.stream {
		return nil, false
	}
	return newEditSink(telegramStreamEditor{tg: t}, channelID, streamMaxRunes, telegramSendChunkLen), true
}

type telegramStreamEditor struct{ tg *Telegram }

func (e telegramStreamEditor) createMessage(ctx context.Context, channelID, text string) (string, error) {
	id, err := e.tg.sendMessage(ctx, channelID, text)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(id, 10), nil
}

func (e telegramStreamEditor) editMessage(ctx context.Context, channelID, id, text string) error {
	mid, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return err
	}
	return e.tg.editMessage(ctx, channelID, mid, text)
}

func (e telegramStreamEditor) deliver(ctx context.Context, channelID, text string) error {
	return e.tg.Send(ctx, channelID, text)
}

func (e telegramStreamEditor) streamLogger() *slog.Logger { return e.tg.log }

func (e telegramStreamEditor) notifyTyping(ctx context.Context, channelID string) {
	_ = e.tg.SendTyping(ctx, channelID)
}
