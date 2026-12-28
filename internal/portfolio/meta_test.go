package portfolio

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tinvest/internal/tinvest"
)

// fakeRef — справочник акций с управляемым сбоем.
type fakeRef struct {
	shareErr error
	divErr   error
}

func (f *fakeRef) ShareByUID(ctx context.Context, uid string) (*tinvest.Instrument, error) {
	return f.ShareByTicker(ctx, uid)
}

func (f *fakeRef) ShareByTicker(context.Context, string) (*tinvest.Instrument, error) {
	if f.shareErr != nil {
		return nil, f.shareErr
	}
	return &tinvest.Instrument{UID: "uid", Name: "Сбер", Sector: "financial"}, nil
}

func (f *fakeRef) Dividends(context.Context, string, time.Time, time.Time) ([]tinvest.Dividend, error) {
	return nil, f.divErr
}

// Сбой справочника не выдаётся за готовую справку, срез долей с ней не пишется,
// а повтор её добирает.
func TestMetaFailureIsNotCached(t *testing.T) {
	for name, ref := range map[string]*fakeRef{
		"share":     {shareErr: errors.New("dns")},
		"dividends": {divErr: &tinvest.APIError{Status: http.StatusTooManyRequests}},
	} {
		t.Run(name, func(t *testing.T) {
			tbank, _ := fakeSources(t)
			c := NewCache(NewCollector(ref, tbank))
			c.refreshSnapshot(t.Context())
			c.refreshMeta(t.Context())
			if _, _, err := c.Meta(); err == nil {
				t.Fatal("неполная справка сохранена как готовая")
			}

			ref.shareErr, ref.divErr = nil, nil
			c.retryIncomplete(t.Context())
			s, _, _ := c.Snapshot()
			m, _, err := c.Meta()
			if err != nil {
				t.Fatal(err)
			}
			if err := m.CheckCovers(s); err != nil {
				t.Error(err)
			}
		})
	}
}

// Акции, которой в справочнике нет, не ждём: запись она не блокирует.
func TestMetaNotFoundShare(t *testing.T) {
	tbank, _ := fakeSources(t)
	c := NewCollector(&fakeRef{shareErr: &tinvest.APIError{Status: http.StatusNotFound}}, tbank)
	s, err := c.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.Meta(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.CheckCovers(s); err != nil {
		t.Error(err)
	}
}

func TestPortfolioFileNeedsFullMeta(t *testing.T) {
	tbank, _ := fakeSources(t)
	s := buildSnapshot(time.Now(), []*SourcePortfolio{tbank.part})
	path := filepath.Join(t.TempDir(), "portfolio.md")
	const doc = "| Сектор |\n| --- |\n| Финансовый сектор |\n"
	if err := os.WriteFile(path, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	err := UpdatePortfolioFile(t.Context(), path, s, &Meta{})
	if err == nil || !strings.Contains(err.Error(), "SBER") {
		t.Errorf("ошибка = %v, ожидалась про SBER", err)
	}
	if got, _ := os.ReadFile(path); string(got) != doc {
		t.Errorf("файл изменился: %q", got)
	}
}

// payoutsDown — источник, у которого портфель есть, а история выплат не отдаётся.
type payoutsDown struct {
	*fakeSource
	down bool
}

func (p *payoutsDown) Payouts(ctx context.Context, now time.Time) (Payouts, error) {
	if p.down {
		return Payouts{}, errors.New("HTTP 429")
	}
	return p.fakeSource.Payouts(ctx, now)
}

// Недостающие выплаты видны в предупреждениях и добираются повтором.
func TestMissingPayoutsWarnedAndRetried(t *testing.T) {
	tbank, fin := fakeSources(t)
	src := &payoutsDown{fakeSource: tbank, down: true}
	c := NewCache(NewCollector(&fakeRef{}, src, fin))
	c.refreshSnapshot(t.Context())
	c.refreshDividends(t.Context())

	s, _, _ := c.Snapshot()
	divs, _, _ := c.Dividends()
	wantDec(t, "Dividends", divs.Total, "7")
	v := BuildYieldView(s, nil, divs, time.Now())
	if len(v.Warnings) != 1 || v.Warnings[0] != "Т-Банк: нет истории выплат, доход за всё время неполный" {
		t.Errorf("Warnings = %q", v.Warnings)
	}

	src.down = false
	c.retryIncomplete(t.Context())
	divs, err := c.CompleteDividends()
	if err != nil {
		t.Fatal(err)
	}
	wantDec(t, "Dividends", divs.Total, "107")
}

// Полнота и сумма выплат читаются вместе, даже когда кеш обновляется.
func TestCompleteDividendsConsistent(t *testing.T) {
	c := NewCache(nil)
	c.divsOK = true
	partial := Payouts{Total: dec(t, "7"), Missing: []string{"tbank"}}
	full := Payouts{Total: dec(t, "107")}
	c.divs = partial

	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 20000 {
			c.mu.Lock()
			c.divs = partial
			if i%2 == 0 {
				c.divs = full
			}
			c.mu.Unlock()
		}
	})
	for range 20000 {
		if d, err := c.CompleteDividends(); err == nil && d.Total.String(0) != "107" {
			t.Errorf("неполная сумма %s прошла как полная", d.Total.String(0))
			break
		}
	}
	wg.Wait()
}
