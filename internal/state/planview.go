package state

// Copied from emma-cli-v3 internal/cli/planview.go (origin/main ec5c3bd):
// planInfo, its price, limit and money verdicts, and the blocker text.
// Adapted: exported for the server's tools, the plan write tools
// included; the table rows, the line and breach texts and OrderResult,
// which render the CLI's tables, are left out.

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	emma "github.com/emma-community/emma-go-sdk-v3"
	"github.com/emma-community/emma-go-sdk-v3/gen/broker"
)

// PlanInfo is what a plan and a plan check have in common: the projection
// with its price and limit verdict, the blockers and the product lines,
// including the ones the platform added.
type PlanInfo struct {
	ID         uuid.UUID
	Name       string
	Version    int
	Executable bool
	Products   []broker.PlanProduct
	projection *broker.DeploymentPlanProjection
	money      *broker.MoneyLimitVerdict
	Blockers   []broker.PlanBlocker
	Open       []broker.OpenAttribute
	lastPrice  *broker.PlanLastPrice
}

// CheckInfo is the PlanInfo of a plan check.
func CheckInfo(c *emma.PlanCheck) PlanInfo {
	return PlanInfo{
		Name: c.Name, Executable: c.IsExecutable, Products: c.Products, projection: c.Projection,
		money: c.MoneyVerdict, Blockers: c.Blockers, Open: c.OpenAttributes,
	}
}

// PlanInfoOf is the PlanInfo of a saved plan.
func PlanInfoOf(p *emma.Plan) PlanInfo {
	return PlanInfo{
		ID: p.PlanId, Name: p.Name, Version: p.VersionNo, Executable: p.IsExecutable,
		Products: p.Products, projection: p.Projection, money: p.MoneyVerdict,
		Blockers: deref(p.Blockers), Open: deref(p.OpenAttributes), lastPrice: p.LastPrice,
	}
}

func deref[T any](p *[]T) []T {
	if p == nil {
		return nil
	}
	return *p
}

// Price is the plan's monthly price, from the projection's cost delta, else
// the last price, else "unknown".
func (p PlanInfo) Price() string {
	if p.projection != nil && p.projection.CostDelta != nil && p.projection.CostDelta.ProposedMonthlyAmount != nil {
		cd := p.projection.CostDelta
		s := fmt.Sprintf("%s %.2f/month (%s)", cd.Currency, *cd.ProposedMonthlyAmount, cd.Confidence)
		if cd.DeltaMonthlyAmount != nil && *cd.DeltaMonthlyAmount != *cd.ProposedMonthlyAmount {
			s += fmt.Sprintf(", change %+.2f", *cd.DeltaMonthlyAmount)
		}
		return s
	}
	if lp := p.lastPrice; lp != nil {
		return fmt.Sprintf("%s %.2f/month (%s, last priced %s)", lp.Currency, lp.MonthlyAmount, lp.Confidence, lp.PricedAt.UTC().Format(time.RFC3339))
	}
	return "unknown"
}

func (p PlanInfo) breaches() []broker.LimitHeadroom {
	if p.projection == nil || p.projection.LimitVerdict == nil {
		return nil
	}
	return deref(p.projection.LimitVerdict.Breaches)
}

// Limits says whether the plan is within the project's limits.
func (p PlanInfo) Limits() string {
	if p.projection == nil || p.projection.LimitVerdict == nil {
		return "unknown"
	}
	if p.projection.LimitVerdict.IsWithinLimits {
		return "within limits"
	}
	return fmt.Sprintf("%d breached", len(p.breaches()))
}

// MoneyLimits is the money limit verdict and its reason.
func (p PlanInfo) MoneyLimits() string {
	if p.money == nil {
		return "unknown"
	}
	s := string(p.money.Status)
	if p.money.Reason != nil {
		s += ": " + *p.money.Reason
	}
	return s
}

// BlockerText is one blocker: its kind, what it is on and its message.
func BlockerText(b broker.PlanBlocker) string {
	s := string(b.BlockerKind)
	switch {
	case b.ProductKey != nil && b.AttributeKey != nil:
		s += " " + *b.ProductKey + "." + *b.AttributeKey
	case b.ProductKey != nil:
		s += " " + *b.ProductKey
	case b.AttributeKey != nil:
		s += " " + *b.AttributeKey
	}
	return s + ": " + b.Message
}
