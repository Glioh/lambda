package durable

import (
	"context"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	taskqueuepb "go.temporal.io/api/taskqueue/v1"
	"go.temporal.io/api/workflowservice/v1"

	"github.com/Glioh/lambda/apps/api/internal/telemetry"
)

// Workers sample the same queue. Dashboards use Maximum rather than summing replicas.
func (c *Client) monitorBacklog(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()

	for {
		c.sampleBacklog(ctx)

		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (c *Client) sampleBacklog(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()

	var counts [2]int64

	for i, kind := range []enumspb.TaskQueueType{enumspb.TASK_QUEUE_TYPE_WORKFLOW, enumspb.TASK_QUEUE_TYPE_ACTIVITY} {
		response, err := c.c.WorkflowService().DescribeTaskQueue(ctx, &workflowservice.DescribeTaskQueueRequest{
			Namespace:     c.cfg.Namespace,
			TaskQueue:     &taskqueuepb.TaskQueue{Name: c.queue(AgentQueue)},
			TaskQueueType: kind,
			ReportStats:   true,
		})
		if err != nil || response.GetStats() == nil {
			if parent.Err() == nil {
				telemetry.QueueUnavailable()
			}

			return
		}

		counts[i] = response.GetStats().GetApproximateBacklogCount()
	}

	telemetry.Backlog(counts[0], counts[1])
}
