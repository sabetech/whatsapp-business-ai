package dedupe

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestMemoryClaimLifecycle(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	m := NewMemory()
	m.now = func() time.Time { return now }

	claim := func() bool {
		ok, err := m.Claim(ctx, "id", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}

	if !claim() {
		t.Fatal("first claim refused")
	}
	if claim() {
		t.Error("second claim allowed while the first lease is live")
	}

	now = now.Add(2 * time.Minute) // worker died; lease expired
	if !claim() {
		t.Error("claim refused after the lease expired")
	}

	_ = m.Done(ctx, "id")
	now = now.Add(time.Hour)
	if claim() {
		t.Error("claim allowed for an answered message")
	}

	_ = m.Release(ctx, "id") // must not undo Done
	if claim() {
		t.Error("Release cleared a done message")
	}

	ok, _ := m.Claim(ctx, "other", time.Minute)
	_ = m.Release(ctx, "other")
	if ok2, _ := m.Claim(ctx, "other", time.Minute); !ok || !ok2 {
		t.Error("released claim could not be taken again")
	}
}

type fakeDynamo struct {
	put       *dynamodb.PutItemInput
	putErr    error
	update    *dynamodb.UpdateItemInput
	del       *dynamodb.DeleteItemInput
	deleteErr error
}

func (f *fakeDynamo) PutItem(_ context.Context, in *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	f.put = in
	return &dynamodb.PutItemOutput{}, f.putErr
}

func (f *fakeDynamo) UpdateItem(_ context.Context, in *dynamodb.UpdateItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	f.update = in
	return &dynamodb.UpdateItemOutput{}, nil
}

func (f *fakeDynamo) DeleteItem(_ context.Context, in *dynamodb.DeleteItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	f.del = in
	return &dynamodb.DeleteItemOutput{}, f.deleteErr
}

func TestDynamoDBClaim(t *testing.T) {
	ctx := context.Background()
	f := &fakeDynamo{}
	d := NewDynamoDB(f, "wa-dedupe")
	d.now = func() time.Time { return time.Unix(1000, 0) }

	ok, err := d.Claim(ctx, "wamid.1", time.Minute)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if aws.ToString(f.put.TableName) != "wa-dedupe" ||
		!strings.Contains(aws.ToString(f.put.ConditionExpression), "attribute_not_exists(id)") {
		t.Errorf("put = %+v", f.put)
	}
	if v := f.put.Item["lease_until"].(*types.AttributeValueMemberN).Value; v != "1060" {
		t.Errorf("lease_until = %s", v)
	}

	// Someone else holds it: DynamoDB rejects the conditional write.
	f.putErr = &types.ConditionalCheckFailedException{Message: aws.String("exists")}
	if ok, err := d.Claim(ctx, "wamid.1", time.Minute); ok || err != nil {
		t.Errorf("held claim: %v %v", ok, err)
	}

	// Any other error is reported, so the job stays queued.
	f.putErr = errors.New("throttled")
	if _, err := d.Claim(ctx, "wamid.1", time.Minute); err == nil {
		t.Error("store error swallowed")
	}

	if err := d.Done(ctx, "wamid.1"); err != nil || !strings.Contains(aws.ToString(f.update.UpdateExpression), ":done") {
		t.Errorf("done: %v %+v", err, f.update)
	}

	// Releasing a message that is already done is not an error.
	f.deleteErr = &types.ConditionalCheckFailedException{Message: aws.String("done")}
	if err := d.Release(ctx, "wamid.1"); err != nil {
		t.Errorf("release: %v", err)
	}
}
