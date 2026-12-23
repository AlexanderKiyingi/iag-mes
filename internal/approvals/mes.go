package approvals

import (
	"context"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/alvor-technologies/iag-platform-go/approvalchain"
	"github.com/alvor-technologies/iag-platform-go/approvalchain/chainstore"
)

// Service is the name MES's chains are stored under.
const Service = "mes"

// StateTable holds one walk per work order and gate (migration 022).
const StateTable = "mes_approval_states"

// Entity is the record kind MES walks.
const Entity = "work_order"

// The two sign-offs on a work order that are approvals of someone else's work.
//
//   - ChainApproval is the go-ahead for expensive work: a work order whose
//     estimate reaches its factory's approval threshold waits for it before it
//     can start. Whether a work order needs it at all stays code (the factory's
//     threshold, set through PATCH /plants); who gives it, and in what order,
//     is the chain.
//   - ChainSupervisor is the supervisor's check once the work is completed.
//
// The technician's sign-off is not a chain: it records who did the work, and the
// person who did it is whoever is signed in (or the name on a paper sheet).
const (
	ChainApproval   = "work_order.approval"
	ChainSupervisor = "work_order.supervisor_check"
)

// DeskApprove and DeskSupervisor are the one desk each seeded chain has.
const (
	DeskApprove    approvalchain.DeskKey = "approve"
	DeskSupervisor approvalchain.DeskKey = "supervisor"
)

// MeasureEstimatedCost is the work order's estimate, supplied to the engine so
// a desk can be added that engages from a cost upward.
const MeasureEstimatedCost = "estimated_cost"

const permApprove = "mes.approve_work_order"

// PermissionRole is the role name a caller carries for a permission they hold.
// The seeded desks are held by it, so "whoever holds mes.approve_work_order" —
// today's rule — holds the desk until someone names groups on the screen.
func PermissionRole(perm string) string { return "permission:" + perm }

func permissionDesk(key approvalchain.DeskKey, label, action string, allowRequester bool) approvalchain.Desk {
	return approvalchain.Desk{
		Key:          key,
		Label:        label,
		RolePatterns: []string{"^" + regexp.QuoteMeta(PermissionRole(permApprove)) + "$"},
		RequiredPerm: permApprove,
		ActionLabel:  action,
		// The person who raised a work order cannot approve it (four eyes, kept
		// in code as well). The supervisor desk lets the requester act because
		// its rule — the technician cannot also check the work — compares the
		// name on the signature, which a paper sheet may make someone else's.
		AllowRequester: allowRequester,
	}
}

// Defaults are the two chains exactly as the code ran before they were stored:
// one desk each, held by whoever holds mes.approve_work_order, no amount band.
//
// Neither moves money. A work order's approval is the go-ahead to spend on
// maintenance, not a payment or a commitment against a budget (parts and
// purchases go through procurement's own chains), so a change to who approves
// does not wait for a second person.
func Defaults() []chainstore.Default {
	return []chainstore.Default{
		{
			Chain: approvalchain.Chain{
				Key: ChainApproval, Label: "Work order approval", TerminalLabel: "Approved",
				Desks: []approvalchain.Desk{permissionDesk(DeskApprove, "Approver", "Approve", false)},
			},
			Measures: []string{MeasureEstimatedCost},
		},
		{
			Chain: approvalchain.Chain{
				Key: ChainSupervisor, Label: "Supervisor check", TerminalLabel: "Checked",
				Desks: []approvalchain.Desk{permissionDesk(DeskSupervisor, "Supervisor", "Sign off", true)},
			},
			Measures: []string{MeasureEstimatedCost},
		},
	}
}

// New builds the gates over MES's pool, seeds the chains (version 1 = today)
// and returns them. The tables come from migration 022; New does not create
// them, and fails if they are missing.
func New(ctx context.Context, pool *pgxpool.Pool) (*Gates, error) {
	st, err := chainstore.New(pool, Service, Defaults())
	if err != nil {
		return nil, err
	}
	if err := st.Seed(ctx); err != nil {
		return nil, fmt.Errorf("seed MES approval chains (is migration 022 applied?): %w", err)
	}
	return &Gates{Store: st, DB: pool, Table: StateTable}, nil
}
