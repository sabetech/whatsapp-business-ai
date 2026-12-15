package dedupe

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// DynamoDBAPI is the part of the DynamoDB client the store uses.
type DynamoDBAPI interface {
	PutItem(ctx context.Context, in *dynamodb.PutItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	UpdateItem(ctx context.Context, in *dynamodb.UpdateItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	DeleteItem(ctx context.Context, in *dynamodb.DeleteItemInput, opts ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
}

// DynamoDB is a Store shared by every server, kept in a DynamoDB table.
//
// Table: partition key "id" (String). Enable TTL on the "expires_at"
// attribute so old entries delete themselves. On-demand capacity is fine.
type DynamoDB struct {
	client DynamoDBAPI
	table  string
	now    func() time.Time
}

func NewDynamoDB(client DynamoDBAPI, table string) *DynamoDB {
	return &DynamoDB{client: client, table: table, now: time.Now}
}

func (d *DynamoDB) Kind() string { return "dynamodb" }

const (
	statusProcessing = "processing"
	statusDone       = "done"
)

func num(t time.Time) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(t.Unix(), 10)}
}

func str(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }

// Claim writes a processing entry, but only if there is none or the
// existing one is an expired claim; DynamoDB checks the condition
// atomically, so two servers cannot both win.
func (d *DynamoDB) Claim(ctx context.Context, id string, lease time.Duration) (bool, error) {
	now := d.now()
	_, err := d.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(d.table),
		Item: map[string]types.AttributeValue{
			"id":          str(id),
			"status":      str(statusProcessing),
			"lease_until": num(now.Add(lease)),
			"expires_at":  num(now.Add(Retention)),
		},
		ConditionExpression: aws.String("attribute_not_exists(id) OR (#s = :processing AND lease_until < :now)"),
		ExpressionAttributeNames: map[string]string{
			"#s": "status",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":processing": str(statusProcessing),
			":now":        num(now),
		},
	})
	if err != nil {
		var failed *types.ConditionalCheckFailedException
		if errors.As(err, &failed) {
			return false, nil
		}
		return false, fmt.Errorf("claim message in DynamoDB: %w", err)
	}
	return true, nil
}

func (d *DynamoDB) Done(ctx context.Context, id string) error {
	_, err := d.client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:        aws.String(d.table),
		Key:              map[string]types.AttributeValue{"id": str(id)},
		UpdateExpression: aws.String("SET #s = :done, expires_at = :exp REMOVE lease_until"),
		ExpressionAttributeNames: map[string]string{
			"#s": "status",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":done": str(statusDone),
			":exp":  num(d.now().Add(Retention)),
		},
	})
	if err != nil {
		return fmt.Errorf("mark message done in DynamoDB: %w", err)
	}
	return nil
}

// Release deletes a claim that is still processing; a done entry is kept.
func (d *DynamoDB) Release(ctx context.Context, id string) error {
	_, err := d.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName:           aws.String(d.table),
		Key:                 map[string]types.AttributeValue{"id": str(id)},
		ConditionExpression: aws.String("#s = :processing"),
		ExpressionAttributeNames: map[string]string{
			"#s": "status",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":processing": str(statusProcessing),
		},
	})
	if err != nil {
		var failed *types.ConditionalCheckFailedException
		if errors.As(err, &failed) {
			return nil
		}
		return fmt.Errorf("release message in DynamoDB: %w", err)
	}
	return nil
}
