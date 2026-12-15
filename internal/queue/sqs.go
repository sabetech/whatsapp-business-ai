package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
)

// SQSAPI is the part of the SQS client the queue uses.
type SQSAPI interface {
	SendMessage(ctx context.Context, in *sqs.SendMessageInput, opts ...func(*sqs.Options)) (*sqs.SendMessageOutput, error)
	ReceiveMessage(ctx context.Context, in *sqs.ReceiveMessageInput, opts ...func(*sqs.Options)) (*sqs.ReceiveMessageOutput, error)
	DeleteMessage(ctx context.Context, in *sqs.DeleteMessageInput, opts ...func(*sqs.Options)) (*sqs.DeleteMessageOutput, error)
}

// SQS is a queue backed by an Amazon SQS standard queue, shared by every
// server.
//
// Set the queue's visibility timeout above the longest time a reply can
// take (the worker allows 3 minutes; 5 minutes is a good value), so a job
// is only redelivered when its worker really stopped. Attach a dead-letter
// queue (redrive policy, e.g. maxReceiveCount 5) so a job that keeps
// failing is set aside instead of retried forever.
type SQS struct {
	client SQSAPI
	url    string
}

// NewSQS creates a queue for the SQS queue at url.
func NewSQS(client SQSAPI, url string) *SQS {
	return &SQS{client: client, url: url}
}

func (q *SQS) Kind() string { return "sqs" }

func (q *SQS) Enqueue(ctx context.Context, job Job) error {
	body, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("encode job: %w", err)
	}
	_, err = q.client.SendMessage(ctx, &sqs.SendMessageInput{
		QueueUrl:    aws.String(q.url),
		MessageBody: aws.String(string(body)),
	})
	if err != nil {
		return fmt.Errorf("send to SQS: %w", err)
	}
	return nil
}

// Receive long-polls for up to 10 jobs. Once ctx is done it returns
// ErrClosed: jobs not yet received stay in SQS for the next server.
func (q *SQS) Receive(ctx context.Context) ([]Delivery, error) {
	if ctx.Err() != nil {
		return nil, ErrClosed
	}

	out, err := q.client.ReceiveMessage(ctx, &sqs.ReceiveMessageInput{
		QueueUrl:            aws.String(q.url),
		MaxNumberOfMessages: 10,
		WaitTimeSeconds:     20,
	})
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return nil, ErrClosed
		}
		return nil, fmt.Errorf("receive from SQS: %w", err)
	}

	deliveries := make([]Delivery, 0, len(out.Messages))
	for _, m := range out.Messages {
		receipt := aws.ToString(m.ReceiptHandle)
		ack := func(ctx context.Context) error {
			_, err := q.client.DeleteMessage(ctx, &sqs.DeleteMessageInput{
				QueueUrl:      aws.String(q.url),
				ReceiptHandle: aws.String(receipt),
			})
			return err
		}

		var job Job
		if err := json.Unmarshal([]byte(aws.ToString(m.Body)), &job); err != nil {
			// A body that cannot be read will never succeed; drop it
			// rather than let it cycle until the dead-letter queue.
			log.Printf("queue: dropping unreadable SQS message %s: %v", aws.ToString(m.MessageId), err)
			if err := ack(ctx); err != nil {
				log.Printf("queue: delete unreadable message: %v", err)
			}
			continue
		}
		deliveries = append(deliveries, NewDelivery(job, ack))
	}
	return deliveries, nil
}
