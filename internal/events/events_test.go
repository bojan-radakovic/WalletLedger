package events

import (
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	eventsv1 "github.com/bojan-radakovic/WalletLedger/gen/wallet/events/v1"
	"github.com/bojan-radakovic/WalletLedger/internal/ledger"
)

func TestEveryOperationHasAType(t *testing.T) {
	for _, operation := range []ledger.Operation{
		ledger.Deposit, ledger.Withdrawal, ledger.Bet, ledger.Win, ledger.Rollback,
	} {
		eventType, err := Type(string(operation))
		if err != nil {
			t.Fatal(err)
		}
		if got := TypeName(eventType); got != string(operation) {
			t.Errorf("%s came back as %s", operation, got)
		}
	}
	for _, name := range []string{"", "UNSPECIFIED", "BONUS"} {
		if _, err := Type(name); err == nil {
			t.Errorf("%q is accepted", name)
		}
	}
}

func TestAnEventSurvivesTheTrip(t *testing.T) {
	betType, err := Type("BET")
	if err != nil {
		t.Fatal(err)
	}
	event := &eventsv1.TransactionCommitted{
		TransactionId: 7, Type: betType, AccountId: 5, Amount: -3000, Currency: "EUR",
		ExternalRef: "bet-1", RoundId: "round-1",
		CreateTime: timestamppb.New(time.Date(2026, 12, 25, 23, 59, 59, 123456000, time.UTC)),
	}
	record, err := Encode(event)
	if err != nil {
		t.Fatal(err)
	}
	if string(record.Key) != "5" {
		t.Errorf("key is %q, want the account", record.Key)
	}
	got, err := Decode(record.Value)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(got, event) {
		t.Errorf("got %v, want %v", got, event)
	}
}

func TestDecode(t *testing.T) {
	const good = `{"transactionId":"1","type":"TRANSACTION_TYPE_BET","amount":"-5","currency":"EUR","createTime":"2026-12-25T10:00:00Z","new":1}`
	if _, err := Decode([]byte(good)); err != nil {
		t.Errorf("a new field must not hurt: %v", err)
	}
	for name, value := range map[string]string{
		"not JSON":       `hello`,
		"empty":          `{}`,
		"unknown type":   `{"transactionId":"1","type":"TRANSACTION_TYPE_BONUS","amount":"-5","currency":"EUR","createTime":"2026-12-25T10:00:00Z"}`,
		"unknown number": `{"transactionId":"1","type":99,"amount":"-5","currency":"EUR","createTime":"2026-12-25T10:00:00Z"}`,
		"no amount":      `{"transactionId":"1","type":"TRANSACTION_TYPE_BET","currency":"EUR","createTime":"2026-12-25T10:00:00Z"}`,
		"no time":        `{"transactionId":"1","type":"TRANSACTION_TYPE_BET","amount":"-5","currency":"EUR"}`,
	} {
		if event, err := Decode([]byte(value)); err == nil {
			t.Errorf("%s: accepted as %v", name, event)
		}
	}
}
