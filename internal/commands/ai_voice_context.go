package commands

import "context"

type aiVoiceKey struct{}

// AIVoiceContext selects the configured AI voice and a PTT output without
// changing the standalone .voice command's argument or ordinary-audio contract.
func AIVoiceContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, aiVoiceKey{}, true)
}

type aiCaptionKey struct{}

// AICaptionContext carries the AI's own caption for the picture it is making.
func AICaptionContext(ctx context.Context, caption string) context.Context {
	return context.WithValue(ctx, aiCaptionKey{}, caption)
}

func isAIVoice(ctx context.Context) bool {
	on, _ := ctx.Value(aiVoiceKey{}).(bool)
	return on
}
