package portfolio

import (
	"context"
	"time"

	"tinvest/internal/tinvest"
)

// SavingsSource — остаток накопительного счёта, заданный вручную. У Т-Банка нет
// публичного API для банковских продуктов, поэтому сумма берётся из конфига и
// целиком идёт в «Кеш»: в полную стоимость и в базу долей, но не в доходность.
type SavingsSource struct {
	amount tinvest.Dec
}

func NewSavingsSource(amount tinvest.Dec) *SavingsSource {
	return &SavingsSource{amount: amount}
}

func (s *SavingsSource) Name() string { return "savings" }

// Portfolio — остаток как свободные деньги, без позиций и изменения за день.
func (s *SavingsSource) Portfolio(context.Context) (*SourcePortfolio, error) {
	return &SourcePortfolio{Value: s.amount, Cash: s.amount}, nil
}

// Payouts — проценты по накопительному счёту не учитываются: их не видно, а
// выплаты в срезе — это доход от бумаг.
func (s *SavingsSource) Payouts(context.Context, time.Time) (Payouts, error) {
	return Payouts{}, nil
}
