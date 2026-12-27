//go:build integration

package services

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/PaulSonOfLars/gotgbot/v2"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type restartClient struct {
	gotgbot.BotClient
	gate  deadlineGate
	calls []int64
	stop  context.CancelFunc
}

func (c *restartClient) RequestWithContext(ctx context.Context, _ string, method string, p map[string]any, _ *gotgbot.RequestOpts) (json.RawMessage, error) {
	return c.gate.do(ctx, func() (json.RawMessage, error) {
		id := p["message_id"].(int64)
		c.calls = append(c.calls, id)
		if len(c.calls) == 2 {
			c.stop()
			return nil, rejected(1)
		}
		return json.RawMessage(`{"message_id":42}`), nil
	})
}

func TestLocalRestartDuringSecondCopy(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27099/?replicaSet=local"))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(context.Background())
	db := client.Database("fixture_" + bson.NewObjectID().Hex())
	defer db.Drop(context.Background())
	if ok, err := ClaimDeliveryRequest(ctx, db, "operation", 9, "payload"); !ok || err != nil {
		t.Fatal(err)
	}
	first, stop := context.WithCancel(ctx)
	fake := &restartClient{stop: stop}
	bot := &gotgbot.Bot{User: gotgbot.User{Id: 42}, BotClient: fake}
	var items []DeliveryItem
	for i := int64(1); i <= 3; i++ {
		items = append(items, DeliveryItem{SourceChatID: -1001, SourceMessageID: i})
	}
	start := time.Now()
	if sent, _, err := DeliverItems(first, bot, db, 9, items, "link", "operation"); sent != 1 || err == nil {
		t.Fatalf("expected interruption after one send: %d %v", sent, err)
	}
	fake.gate = deadlineGate{}
	for range 2 {
		if err := recoverFloodDeliveries(ctx, bot, db); err != nil {
			t.Fatal(err)
		}
	}
	if time.Since(start) < time.Second || !reflect.DeepEqual(fake.calls, []int64{1, 2, 2, 3}) {
		t.Fatal(fake.calls)
	}
	if err := db.Collection("delivery_requests").FindOne(ctx, bson.M{"request_key": "operation", "status": "done", "sent": 3}).Err(); err != nil {
		t.Fatal(err)
	}
}
