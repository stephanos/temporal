// Command capture records the Event History of one workflow that runs two activities and writes
// it as protojson, the form `temporal workflow show -o json` gives.
//
// It runs against a local `temporal server start-dev`, not the repository's test cluster, and
// is run by hand: the gate judges only the committed bytes of `../two-activities.json`.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
	"google.golang.org/protobuf/encoding/protojson"
)

const taskQueue = "history-capture"

// Complete is activity A: it returns on its first attempt.
func Complete(context.Context) error { return nil }

// FailForGood is activity B: its first attempt fails with an error the policy must not retry.
func FailForGood(context.Context) error {
	return temporal.NewNonRetryableApplicationError("b fails for good", "BFailure", nil)
}

// TwoActivities runs A, then B, and completes whatever B returns.
func TwoActivities(ctx workflow.Context) error {
	options := workflow.ActivityOptions{
		StartToCloseTimeout: time.Minute,
		RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 2},
	}
	ctx = workflow.WithActivityOptions(ctx, options)
	if err := workflow.ExecuteActivity(ctx, Complete).Get(ctx, nil); err != nil {
		return err
	}
	var failure *temporal.ActivityError
	if err := workflow.ExecuteActivity(ctx, FailForGood).Get(ctx, nil); err != nil && !errors.As(err, &failure) {
		return err
	}
	return nil
}

func main() {
	address := flag.String("address", "127.0.0.1:17233", "frontend address of the dev server")
	out := flag.String("out", "two-activities.json", "file to write")
	flag.Parse()
	if err := run(*address, *out); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(address, out string) error {
	c, err := client.Dial(client.Options{HostPort: address, Identity: "history-capture"})
	if err != nil {
		return fmt.Errorf("dial %s: %w", address, err)
	}
	defer c.Close()

	w := worker.New(c, taskQueue, worker.Options{})
	w.RegisterWorkflow(TwoActivities)
	w.RegisterActivity(Complete)
	w.RegisterActivity(FailForGood)
	if err := w.Start(); err != nil {
		return fmt.Errorf("start worker: %w", err)
	}
	defer w.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	execution, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:        "history-capture-two-activities",
		TaskQueue: taskQueue,
	}, TwoActivities)
	if err != nil {
		return fmt.Errorf("start workflow: %w", err)
	}
	if err := execution.Get(ctx, nil); err != nil {
		return fmt.Errorf("workflow: %w", err)
	}

	history := &historypb.History{}
	events := c.GetWorkflowHistory(ctx, execution.GetID(), execution.GetRunID(), false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for events.HasNext() {
		event, err := events.Next()
		if err != nil {
			return fmt.Errorf("read history: %w", err)
		}
		history.Events = append(history.Events, event)
	}
	data, err := protojson.MarshalOptions{Multiline: true, Indent: "  "}.Marshal(history)
	if err != nil {
		return fmt.Errorf("marshal history: %w", err)
	}
	return os.WriteFile(out, append(data, '\n'), 0o644)
}
