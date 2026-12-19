package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/medivhc/agent-runtime/internal/cred"
	"github.com/medivhc/agent-runtime/internal/session"
	"github.com/medivhc/agent-runtime/internal/tools"
)

// prepareToolCall resolves credential requirements for one tool invocation.
// It returns a cleanup function that must run after the tool returns and an
// optional failure Result that short-circuits the tool call. Failures are
// fail-closed: a tool that declares a credential is never invoked without a
// valid grant.
func (e *Engine) prepareToolCall(ctx context.Context, s *session.Session, t *session.Turn, call tools.Call) (tools.Call, func(), *tools.Result) {
	if e.deps.Tools == nil {
		return call, nil, nil
	}
	tool, ok := e.deps.Tools.Lookup(call.Name)
	if !ok {
		return call, nil, nil
	}
	credTool, ok := tool.(tools.Credentialed)
	if !ok {
		return call, nil, nil
	}
	ids, err := credTool.RequiredCredentials(call)
	if err != nil {
		res := credentialErrorResult("invalid_arguments", tools.OutcomeError, err.Error())
		return call, nil, &res
	}
	if len(ids) == 0 {
		return call, nil, nil
	}
	if e.deps.Cred == nil {
		res := credentialErrorResult("credential_unavailable", tools.OutcomeDenied, "credential broker is not configured")
		return call, nil, &res
	}

	leases := make([]string, 0, len(ids))
	revokeAll := func() {
		rctx, cancel := context.WithTimeout(context.Background(), finishTimeout)
		defer cancel()
		for _, id := range leases {
			_ = e.deps.Cred.Revoke(rctx, id)
		}
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		lease, err := e.deps.Cred.Acquire(ctx, cred.LeaseRequest{
			SessionID:    s.ID,
			TurnID:       t.ID,
			ToolCallID:   call.ID,
			CredentialID: id,
			Purpose:      "tool:" + call.Name,
		})
		if err != nil {
			revokeAll()
			res := credentialFailureResult(err)
			return call, nil, &res
		}
		leases = append(leases, lease.ID)
	}
	if len(leases) == 0 {
		res := credentialErrorResult("credential_invalid", tools.OutcomeError, "no credential ids requested")
		return call, nil, &res
	}
	grants, err := e.deps.Cred.Grants(ctx, leases)
	if err != nil {
		revokeAll()
		res := credentialFailureResult(err)
		return call, nil, &res
	}
	if grants == nil {
		revokeAll()
		res := credentialErrorResult("credential_invalid", tools.OutcomeError, "credential broker returned no grants")
		return call, nil, &res
	}
	call.Credentials = grants
	cleanup := func() {
		_ = grants.Close()
	}
	return call, cleanup, nil
}

func credentialFailureResult(err error) tools.Result {
	switch {
	case errors.Is(err, cred.ErrScopeDenied):
		return credentialErrorResult("credential_scope_denied", tools.OutcomeDenied, err.Error())
	case errors.Is(err, cred.ErrCredentialNotFound):
		return credentialErrorResult("credential_not_found", tools.OutcomeDenied, err.Error())
	case errors.Is(err, cred.ErrCredentialInvalid):
		return credentialErrorResult("credential_invalid", tools.OutcomeDenied, err.Error())
	case errors.Is(err, cred.ErrLeaseExpired):
		return credentialErrorResult("credential_expired", tools.OutcomeDenied, err.Error())
	case errors.Is(err, cred.ErrVaultUnauthorized):
		return credentialErrorResult("vault_unauthorized", tools.OutcomeError, err.Error())
	case errors.Is(err, cred.ErrVaultUnavailable):
		return credentialErrorResult("vault_unavailable", tools.OutcomeError, err.Error())
	default:
		return credentialErrorResult("credential_error", tools.OutcomeError, err.Error())
	}
}

func credentialErrorResult(code, outcome, message string) tools.Result {
	safe := string(tools.BasicRedactor{}.Redact([]byte(fmt.Sprint(message))))
	payload, _ := json.Marshal(map[string]string{
		"error":   code,
		"message": safe,
	})
	return tools.Result{
		Content: string(payload),
		IsError: true,
		Meta: map[string]string{
			tools.MetaOutcome:   outcome,
			tools.MetaErrorCode: code,
		},
	}
}
