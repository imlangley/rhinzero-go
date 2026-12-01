package commands

import "context"

type aiVoiceKey struct{}

// AIVoiceContext selects the configured AI voice and a PTT output without
// changing the standalone .voice command's argument or ordinary-audio contract.
func AIVoiceContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, aiVoiceKey{}, true)
}

func isAIVoice(ctx context.Context) bool {
	on, _ := ctx.Value(aiVoiceKey{}).(bool)
	return on
}
