// Package events describes how the events of the wallet travel through Redpanda.
package events

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"google.golang.org/protobuf/encoding/protojson"

	eventsv1 "github.com/bojan-radakovic/WalletLedger/gen/wallet/events/v1"
	walletv1 "github.com/bojan-radakovic/WalletLedger/gen/wallet/v1"
)

// Topic has an event for every transaction.
const Topic = "wallet.transactions"

const (
	partitions = 6
	typePrefix = "TRANSACTION_TYPE_"
)

// CreateTopic creates the topic if it does not exist.
func CreateTopic(ctx context.Context, client *kgo.Client) error {
	topic := kmsg.NewCreateTopicsRequestTopic()
	topic.Topic = Topic
	topic.NumPartitions = partitions
	topic.ReplicationFactor = -1 // the default of the cluster
	// The relay deletes its row once an event is confirmed, so confirmed must mean on the disk.
	config := kmsg.NewCreateTopicsRequestTopicConfig()
	config.Name, config.Value = "write.caching", kmsg.StringPtr("false")
	topic.Configs = append(topic.Configs, config)

	request := kmsg.NewPtrCreateTopicsRequest()
	request.Topics = append(request.Topics, topic)
	response, err := request.RequestWith(ctx, client)
	if err != nil {
		return fmt.Errorf("create topic: %w", err)
	}
	for _, topic := range response.Topics {
		err := kerr.ErrorForCode(topic.ErrorCode)
		if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
			return fmt.Errorf("create topic %s: %w", topic.Topic, err)
		}
	}
	return nil
}

// Type returns the type of an event for a transaction type of the database, such as BET.
func Type(name string) (walletv1.TransactionType, error) {
	number := walletv1.TransactionType_value[typePrefix+name]
	if number == 0 {
		return 0, fmt.Errorf("unknown transaction type %q", name)
	}
	return walletv1.TransactionType(number), nil
}

// TypeName is the reverse of Type.
func TypeName(t walletv1.TransactionType) string {
	return strings.TrimPrefix(t.String(), typePrefix)
}

// Encode makes a record of an event. The account is the key, so its events stay in order.
func Encode(event *eventsv1.TransactionCommitted) (*kgo.Record, error) {
	value, err := protojson.Marshal(event)
	if err != nil {
		return nil, err
	}
	key := strconv.FormatInt(event.GetAccountId(), 10)
	return &kgo.Record{Topic: Topic, Key: []byte(key), Value: value}, nil
}

// Decode reads an event and checks that it has what a consumer needs. It ignores fields that it does
// not know, so new ones can be added.
func Decode(value []byte) (*eventsv1.TransactionCommitted, error) {
	event := &eventsv1.TransactionCommitted{}
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(value, event); err != nil {
		return nil, err
	}
	_, known := walletv1.TransactionType_name[int32(event.GetType())]
	switch {
	case event.GetTransactionId() <= 0:
		return nil, errors.New("no transaction id")
	case !known || event.GetType() == walletv1.TransactionType_TRANSACTION_TYPE_UNSPECIFIED:
		return nil, errors.New("unknown transaction type")
	case event.GetAmount() == 0 || event.GetCurrency() == "":
		return nil, errors.New("no amount or currency")
	case !event.GetCreateTime().IsValid():
		return nil, errors.New("no valid time")
	}
	return event, nil
}
