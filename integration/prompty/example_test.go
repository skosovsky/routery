package prompty_test

import (
	"context"
	"fmt"

	"github.com/skosovsky/prompty"

	"github.com/skosovsky/routery"
	adapter "github.com/skosovsky/routery/integration/prompty"
)

func ExampleExecuteStream() {
	var invoker prompty.Invoker = new(model)
	handler := adapter.ExecuteStream(invoker, prompty.StreamNative)
	result, err := routery.InvokeRouteHandler(context.Background(), prompty.SimplePrompt("Hello"), handler)
	if err != nil {
		panic(err)
	}
	defer result.Lifetime.Close()
	for _, readErr := range result.Payload.Events() {
		if readErr != nil {
			break
		}
	}
	status := result.Payload.Status()
	if status.Err == nil && status.State == prompty.StreamCompleted && status.Result != nil {
		fmt.Println(status.Result.Outcome)
	}
	// Output: completed
}
