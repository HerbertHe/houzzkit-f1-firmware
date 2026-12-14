package daemon

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/crypto/ssh"
)

func testMCPKey(t *testing.T) string {
	t.Helper()
	key, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	public, err := ssh.NewPublicKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(public)))
}

func TestMCPKeyRegistryLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	now := time.Now().UTC()
	public := testMCPKey(t)
	edit := func(change mcpChange) error {
		return changeMCPRegistry(path, func(s *mcpRegistry) error { return s.edit(change, "admin", now, mcpSSDTarget{}) })
	}
	invalid := []string{"command=\"sh\" " + public, public + "\n" + public, "private"}
	for _, key := range invalid {
		if _, _, err := parseMCPPublicKey(key); err == nil {
			t.Fatalf("accepted invalid key %q", key)
		}
	}
	if err := edit(mcpChange{Action: "create", Name: "Codex", Days: 2, PublicKey: public}); err != nil {
		t.Fatal(err)
	}
	if err := edit(mcpChange{Action: "create", Name: "Duplicate", Days: 2, PublicKey: public + " note"}); err == nil {
		t.Fatal("accepted duplicate fingerprint")
	}
	state, err := readMCPRegistry(path)
	if err != nil || len(state.Keys) != 1 {
		t.Fatalf("registry: %v %v", state.Keys, err)
	}
	var id string
	for keyID, key := range state.Keys {
		id = keyID
		if !mcpKeyID(id) || len(key.Tools) != 0 || !key.active(now) || key.active(now.Add(48*time.Hour)) {
			t.Fatalf("new credential: %+v", key)
		}
	}
	if err := edit(mcpChange{Action: "grant", ID: id, Tools: []string{"device_health"}}); err != nil {
		t.Fatal(err)
	}
	if err := edit(mcpChange{Action: "rotate", ID: id, PublicKey: testMCPKey(t)}); err != nil {
		t.Fatal(err)
	}
	state, err = readMCPRegistry(path)
	if err != nil || len(state.Keys) != 2 || state.Keys[id].active(now) {
		t.Fatalf("rotation did not revoke old key: %v %v", state.Keys, err)
	}
	for newID, key := range state.Keys {
		if newID != id && (!key.active(now) || len(key.Tools) != 1 || key.Tools[0] != "device_health") {
			t.Fatalf("rotation changed permissions: %+v", key)
		}
	}
}

func TestMCPApprovalBoundToCredentialTargetAndUse(t *testing.T) {
	now := time.Now().UTC()
	newState := func() mcpRegistry {
		key := mcpKey{ID: "a", Name: "Codex", State: "enabled", Tools: []string{"retry_ssd_mount"}, Expires: now.Add(time.Hour)}
		return mcpRegistry{Keys: map[string]mcpKey{"a": key, "b": key}, Approvals: map[string]mcpApproval{}}
	}
	state := newState()
	target := mcpSSDTarget{id: "original", uuid: "ssd-uuid", revision: "original-record"}
	call := mcpCall{Tool: "retry_ssd_mount"}
	data, err := authorizeMCPCall(&state, "a", call, target, now)
	if err != nil || data["status"] != "approval_required" {
		t.Fatalf("initial approval = %v, %v", data, err)
	}
	call.Approval = data["approval_id"].(string)
	if err := state.edit(mcpChange{Action: "approve", ID: call.Approval}, "admin", now, mcpSSDTarget{id: target.id, uuid: target.uuid, revision: "replacement-record"}); err == nil {
		t.Fatal("confirmed a stale SSD binding")
	}
	if err := state.edit(mcpChange{Action: "approve", ID: call.Approval}, "admin", now, target); err != nil {
		t.Fatal(err)
	}
	pending, err := authorizeMCPCall(&state, "a", mcpCall{Tool: call.Tool}, target, now)
	if err != nil || pending["status"] != "approved" || pending["approval_id"] != call.Approval {
		t.Fatalf("client could not recover its approved request: %+v %v", pending, err)
	}
	if _, err := authorizeMCPCall(&state, "b", call, target, now); err == nil {
		t.Fatal("allowed a different credential")
	}
	if _, err := authorizeMCPCall(&state, "a", call, mcpSSDTarget{id: target.id, uuid: target.uuid, revision: "replacement-record"}, now); err == nil {
		t.Fatal("allowed different SSD binding")
	}
	if data, err := authorizeMCPCall(&state, "a", call, target, now); err != nil || data != nil {
		t.Fatalf("failed to consume valid approval: %v %v", data, err)
	}
	if _, err := authorizeMCPCall(&state, "a", call, target, now); err == nil {
		t.Fatal("allowed approval replay")
	}
	if err := state.edit(mcpChange{Action: "revoke", ID: "a"}, "admin", now, target); err != nil {
		t.Fatal(err)
	}
	if _, err := authorizeMCPCall(&state, "a", mcpCall{Tool: call.Tool}, target, now); err == nil {
		t.Fatal("authorized a revoked session")
	}
	if state.Audit[len(state.Audit)-1].State != "denied" {
		t.Fatal("missing denial audit")
	}
	auditCount := len(state.Audit)
	if _, err := authorizeMCPCall(&state, "a", mcpCall{Tool: call.Tool}, target, now); err == nil {
		t.Fatal("authorized a repeated call from a revoked session")
	}
	if len(state.Audit) != auditCount {
		t.Fatal("duplicate denial evicted earlier audit entries")
	}
	state = newState()
	data, _ = authorizeMCPCall(&state, "a", mcpCall{Tool: call.Tool}, target, now)
	call.Approval = data["approval_id"].(string)
	if err := state.edit(mcpChange{Action: "approve", ID: call.Approval}, "admin", now.Add(5*time.Minute), target); err == nil {
		t.Fatal("accepted expired approval")
	}
}

func TestMCPApprovalRevisionChangesWhenSameSSDIsRebound(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ssd.json")
	binding := ssdBinding{Disk: strings.Repeat("a", 64), Partition: "12345678-1234-4234-9234-123456789abc", UUID: "12345678-1234-4234-9234-123456789abc"}
	if err := writeSSDBinding(path, binding); err != nil {
		t.Fatal(err)
	}
	first := readMCPSSDTarget(path)
	if first.revision == "" || first.id != ssdBindingID(binding) {
		t.Fatalf("unexpected first binding: %+v", first)
	}
	if stable := readMCPSSDTarget(path); stable != first {
		t.Fatalf("existing binding changed on read: %+v", stable)
	}
	if err := writeSSDBinding(path, binding); err != nil {
		t.Fatal(err)
	}
	rebound := readMCPSSDTarget(path)
	if rebound.id != first.id || rebound.uuid != first.uuid || rebound.revision == first.revision || rebound.revision == "" {
		t.Fatalf("rebinding same SSD did not change only the approval revision: %+v", rebound)
	}
}

func TestMCPSystemdState(t *testing.T) {
	cases := map[string]string{
		"LoadState=loaded\nActiveState=active\n":      "active",
		"ActiveState=inactive\nLoadState=not-found\n": "not-found",
		"LoadState=loaded\nActiveState=inactive\n":    "inactive",
		"LoadState=loaded\nActiveState=failed\n":      "failed",
		"":                                            "unknown",
	}
	for output, want := range cases {
		if got := mcpSystemdState(output); got != want {
			t.Errorf("state for %q = %q, want %q", output, got, want)
		}
	}
}

func TestMCPRevocationDuringMaintenanceKeepsAudit(t *testing.T) {
	m := maintenance{dir: t.TempDir()}
	path := filepath.Join(m.dir, "mcp.json")
	unlock, err := m.lockData()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	create := mcpChange{Action: "create", Name: "Codex", Days: 1, PublicKey: testMCPKey(t)}
	if err := m.applyMCPChange(path, create, "admin"); !errors.Is(err, errMaintenanceBusy) {
		t.Fatalf("creation while busy: %v", err)
	}
	now := time.Now().UTC()
	err = changeMCPRegistry(path, func(s *mcpRegistry) error {
		return s.edit(create, "admin", now, mcpSSDTarget{})
	})
	if err != nil {
		t.Fatal(err)
	}
	state, err := readMCPRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	for id := range state.Keys {
		if err := m.applyMCPChange(path, mcpChange{Action: "revoke", ID: id}, "admin"); err != nil {
			t.Fatalf("revocation while maintenance lock held: %v", err)
		}
		err := changeMCPRegistry(path, func(s *mcpRegistry) error {
			return s.edit(mcpChange{Action: "forget", ID: id}, "admin", now, mcpSSDTarget{})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	state, err = readMCPRegistry(path)
	if err != nil || len(state.Keys) != 0 || len(state.Audit) != 3 {
		t.Fatalf("registry after removal: %+v, %v", state, err)
	}
	for _, event := range state.Audit {
		if event.ClientName != "Codex" || event.Fingerprint == "" {
			t.Fatalf("audit lost client identity: %+v", event)
		}
	}
}

func TestMCPClearAuditKeepsCredentialsAndApprovals(t *testing.T) {
	m := maintenance{dir: t.TempDir()}
	path := filepath.Join(m.dir, "mcp.json")
	now := time.Now().UTC()
	target := mcpSSDTarget{id: "binding", uuid: "ssd-uuid", revision: "active-record"}
	var keyID, approvalID string
	if err := changeMCPRegistry(path, func(s *mcpRegistry) error {
		if err := s.edit(mcpChange{Action: "create", Name: "Codex", PublicKey: testMCPKey(t), Days: 1}, "admin", now, target); err != nil {
			return err
		}
		for id := range s.Keys {
			keyID = id
		}
		if err := s.edit(mcpChange{Action: "grant", ID: keyID, Tools: []string{"retry_ssd_mount"}}, "admin", now, target); err != nil {
			return err
		}
		reply, err := authorizeMCPCall(s, keyID, mcpCall{Tool: "retry_ssd_mount"}, target, now)
		if err != nil {
			return err
		}
		approvalID = reply["approval_id"].(string)
		return s.edit(mcpChange{Action: "approve", ID: approvalID}, "admin", now, target)
	}); err != nil {
		t.Fatal(err)
	}

	unlock, err := m.lockData()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if err := m.applyMCPChange(path, mcpChange{Action: "clear-audit"}, "admin"); err != nil {
		t.Fatalf("clear audit during maintenance: %v", err)
	}
	state, err := readMCPRegistry(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Audit) != 1 || state.Audit[0].Action != "clear-audit" || state.Audit[0].Cleared != 4 {
		t.Fatalf("unexpected audit after clear: %+v", state.Audit)
	}
	if _, err := authorizeMCPCall(&state, keyID, mcpCall{Tool: "retry_ssd_mount", Approval: approvalID}, target, now); err != nil {
		t.Fatalf("audit clear affected the credential or approval: %v", err)
	}
	if len(state.Audit) != 2 || state.Audit[1].State != "started" {
		t.Fatalf("audit stopped after clearing: %+v", state.Audit)
	}
}

func TestMCPOperationCancellationBoundary(t *testing.T) {
	deadline := time.Now().Add(time.Minute)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	accepted, finish := acceptedMCPWriteContext(ctx)
	defer finish()

	cancel()
	if err := accepted.Err(); err != nil {
		t.Fatalf("an accepted write lost its context when SSH disconnected: %v", err)
	}
	if got, ok := accepted.Deadline(); !ok || !got.Equal(deadline) {
		t.Fatalf("an accepted write lost its original deadline: %v", got)
	}
	if _, err := executeMCP(ctx, "client", mcpCall{Tool: "retry_ssd_mount"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled call was not rejected before authorization: %v", err)
	}
}

func TestMCPProtocolListsGrantsAndAcceptsApprovalArgument(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	calls := make(chan mcpCall, 1)
	catalog := make(chan mcpResponse, 1)
	server := makeMCPServer(func(_ context.Context, call mcpCall) (mcpResponse, error) {
		calls <- call
		return mcpResponse{Data: map[string]any{"status": "mounted"}}, nil
	}, func(ctx context.Context) ([]mcpTool, error) {
		select {
		case response := <-catalog:
			if response.Error != "" {
				return nil, errors.New(response.Error)
			}
			return response.Tools, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "htool-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	catalog <- mcpResponse{Tools: mcpTools[3:]}
	tools, err := session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "retry_ssd_mount" {
		t.Fatalf("tools %v: %v", tools, err)
	}
	reply, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "retry_ssd_mount", Arguments: map[string]any{"approval_id": "approval"}})
	if err != nil || reply.IsError {
		t.Fatalf("call: %v %v", reply, err)
	}
	catalog <- mcpResponse{Tools: mcpTools[:1]}
	tools, err = session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "device_health" {
		t.Fatalf("the existing session kept an old grant: %v %v", tools, err)
	}
	catalog <- mcpResponse{}
	tools, err = session.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 0 {
		t.Fatalf("client without grants: %v %v", tools, err)
	}
	catalog <- mcpResponse{}
	skill, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpSkillURI})
	if err != nil || len(skill.Contents) != 1 || !strings.Contains(skill.Contents[0].Text, "name: houzzkit-maintenance") {
		t.Fatalf("skill resource: %v %v", skill, err)
	}
	catalog <- mcpResponse{Error: "revoked"}
	if _, err := session.ListTools(ctx, nil); err == nil {
		t.Fatal("tool catalog served after revocation")
	}
	catalog <- mcpResponse{Error: "revoked"}
	if _, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpSkillURI}); err == nil {
		t.Fatal("skill served after revocation")
	}
	if call := <-calls; call.Approval != "approval" || call.Tool != "retry_ssd_mount" {
		t.Fatalf("broker call: %+v", call)
	}
}
