package rpc

import (
	"context"
	"testing"

	"github.com/solana-foundation/solana-go/v2"
)

// Tests for cross-checking several RPC endpoints.

const (
	testActivePubkey = "11111111111111111111111111111112"
	testOtherPubkey  = "11111111111111111111111111111113"
)

func nodeEntry(pubkey, gossip string) map[string]interface{} {
	return map[string]interface{}{"pubkey": pubkey, "gossip": gossip, "version": "4.5.1"}
}

func gossipOf(t *testing.T, c *Client, pubkey string) (string, bool) {
	t.Helper()
	nodes, err := c.GetClusterNodes(context.Background())
	if err != nil {
		t.Fatalf("GetClusterNodes() error = %v", err)
	}
	for _, node := range nodes {
		if node.Pubkey.String() == pubkey {
			return *node.Gossip, true
		}
	}
	return "", false
}

func TestClusterNodesOneIncompleteEndpointCannotHideANode(t *testing.T) {
	full := []interface{}{nodeEntry(testActivePubkey, "1.1.1.1:8001"), nodeEntry(testOtherPubkey, "2.2.2.2:8001")}
	incomplete := []interface{}{nodeEntry(testOtherPubkey, "2.2.2.2:8001")}
	bad := mockSolanaRPCServer(t, map[string]interface{}{"getClusterNodes": incomplete})
	good1 := mockSolanaRPCServer(t, map[string]interface{}{"getClusterNodes": full})
	good2 := mockSolanaRPCServer(t, map[string]interface{}{"getClusterNodes": full})

	// Whatever position the incomplete endpoint has, and call after call, the node stays visible.
	for _, urls := range [][]string{{bad.URL, good1.URL, good2.URL}, {good1.URL, bad.URL, good2.URL}, {good1.URL, good2.URL, bad.URL}} {
		c := NewClient("test", urls...)
		for call := 0; call < 6; call++ {
			if _, ok := gossipOf(t, c, testActivePubkey); !ok {
				t.Fatalf("urls %v call %d: active node missing from the combined answer", urls, call)
			}
		}
	}
}

func TestClusterNodesMissingEverywhereIsMissing(t *testing.T) {
	incomplete := []interface{}{nodeEntry(testOtherPubkey, "2.2.2.2:8001")}
	a := mockSolanaRPCServer(t, map[string]interface{}{"getClusterNodes": incomplete})
	b := mockSolanaRPCServer(t, map[string]interface{}{"getClusterNodes": incomplete})
	if _, ok := gossipOf(t, NewClient("test", a.URL, b.URL), testActivePubkey); ok {
		t.Fatal("a node no endpoint lists must not appear")
	}
}

func TestClusterNodesAddressDisagreementMajorityThenFirst(t *testing.T) {
	at := func(addr string) map[string]interface{} {
		return map[string]interface{}{"getClusterNodes": []interface{}{nodeEntry(testActivePubkey, addr)}}
	}
	oldAddr, newAddr := mockSolanaRPCServer(t, at("1.1.1.1:8001")), mockSolanaRPCServer(t, at("3.3.3.3:8001"))
	newAddr2 := mockSolanaRPCServer(t, at("3.3.3.3:8001"))
	if got, _ := gossipOf(t, NewClient("test", oldAddr.URL, newAddr.URL, newAddr2.URL), testActivePubkey); got != "3.3.3.3:8001" {
		t.Errorf("majority address: got %s, want 3.3.3.3:8001", got)
	}
	if got, _ := gossipOf(t, NewClient("test", oldAddr.URL, newAddr.URL), testActivePubkey); got != "1.1.1.1:8001" {
		t.Errorf("tie goes to the first endpoint: got %s, want 1.1.1.1:8001", got)
	}
}

func TestClusterNodesSurvivesFailingEndpointsAndFailsWhenAllFail(t *testing.T) {
	full := []interface{}{nodeEntry(testActivePubkey, "1.1.1.1:8001")}
	good := mockSolanaRPCServer(t, map[string]interface{}{"getClusterNodes": full})
	down1, down2 := mockFailingServer(t), mockFailingServer(t)
	if _, ok := gossipOf(t, NewClient("test", down1.URL, good.URL, down2.URL), testActivePubkey); !ok {
		t.Fatal("one working endpoint is enough")
	}
	if _, err := NewClient("test", down1.URL, down2.URL).GetClusterNodes(context.Background()); err == nil {
		t.Fatal("expected an error when every endpoint fails")
	}
}

func TestPickVoteLag(t *testing.T) {
	lag := func(found bool, lastVote, slot uint64) VoteLag {
		return VoteLag{Found: found, LastVote: lastVote, ActivatedStake: 5000, ProcessedSlot: slot}
	}
	tests := []struct {
		name      string
		lags      []VoteLag
		wantSlots uint64
		wantFound bool
	}{
		{"one endpoint says not landing, two say landing", []VoteLag{lag(true, 900, 1000), lag(true, 998, 1000), lag(true, 999, 1001)}, 2, true},
		{"all say not landing", []VoteLag{lag(true, 900, 1000), lag(true, 900, 1002), lag(true, 901, 1001)}, 100, true},
		{"a frozen endpoint cannot hide an outage", []VoteLag{lag(true, 498, 500), lag(true, 900, 1000), lag(true, 900, 1001)}, 100, true},
		{"an endpoint that knows the account beats one that does not", []VoteLag{lag(false, 0, 1000), lag(true, 990, 1000)}, 10, true},
		{"nobody knows the account", []VoteLag{lag(false, 0, 1000), lag(false, 0, 1001)}, 1000, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := pickVoteLag(tt.lags)
			if got.Slots() != tt.wantSlots || got.Found != tt.wantFound {
				t.Errorf("pickVoteLag() = %+v (lag %d), want lag %d found %t", got, got.Slots(), tt.wantSlots, tt.wantFound)
			}
		})
	}
}

func TestGetVoteLagAsksEveryEndpoint(t *testing.T) {
	votePubkey := solana.MustPublicKeyFromBase58(testVotePubkey)
	stuck := mockSolanaRPCServer(t, map[string]interface{}{"getVoteAccounts": voteAccountsWith(testVotePubkey, 900, 5000), "getSlot": 1000})
	fine := mockSolanaRPCServer(t, map[string]interface{}{"getVoteAccounts": voteAccountsWith(testVotePubkey, 999, 5000), "getSlot": 1000})
	for _, urls := range [][]string{{stuck.URL, fine.URL}, {fine.URL, stuck.URL}} {
		got, err := NewClient("test", urls...).GetVoteLag(context.Background(), votePubkey)
		if err != nil || got.Slots() != 1 {
			t.Errorf("urls %v: GetVoteLag() = %+v err %v, want lag 1", urls, got, err)
		}
	}
	both, err := NewClient("test", stuck.URL, stuck.URL+"/").GetVoteLag(context.Background(), votePubkey)
	if err != nil || both.Slots() != 100 {
		t.Errorf("every endpoint lagging: GetVoteLag() = %+v err %v, want lag 100", both, err)
	}
}
