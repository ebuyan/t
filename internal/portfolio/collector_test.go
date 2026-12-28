package portfolio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tinvest/internal/tinvest"
)

// fakeSource — источник с управляемым сбоем.
type fakeSource struct {
	name    string
	part    *SourcePortfolio
	payouts Payouts
	err     error
}

func (f *fakeSource) Name() string { return f.name }

func (f *fakeSource) Portfolio(context.Context) (*SourcePortfolio, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.part, nil
}

func (f *fakeSource) Payouts(context.Context, time.Time) (Payouts, error) {
	return f.payouts, f.err
}

func fakeSources(t *testing.T) (tbank, fin *fakeSource) {
	t.Helper()
	tbank = &fakeSource{name: "tbank", payouts: Payouts{Total: dec(t, "100")}, part: &SourcePortfolio{
		Value: dec(t, "1000"), DayChange: dec(t, "10"),
		Positions: []Position{position(t, "SBER", KindShare, "1000", "50", "10")},
	}}
	fin = &fakeSource{name: "finam", payouts: Payouts{Total: dec(t, "7")}, part: &SourcePortfolio{
		Value: dec(t, "500"), DayChange: dec(t, "5"),
		Positions: []Position{position(t, "XACCSK", KindFund, "500", "-20", "5")},
	}}
	return tbank, fin
}

func wantDec(t *testing.T, name string, got tinvest.Dec, want string) {
	t.Helper()
	if got.String(0) != want {
		t.Errorf("%s = %s, ожидалось %s", name, got.String(0), want)
	}
}

// Сбой одного источника не мешает обновить другой: берутся его прошлые данные.
func TestCollectorUsesLastGood(t *testing.T) {
	tbank, fin := fakeSources(t)
	c := NewCollector(nil, tbank, fin)
	if _, err := c.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}

	fin.err = errors.New("HTTP 401")
	tbank.part = &SourcePortfolio{Value: dec(t, "2000"), DayChange: dec(t, "20"),
		Positions: []Position{position(t, "SBER", KindShare, "2000", "50", "20")}}
	s, err := c.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantDec(t, "PortfolioValue", s.PortfolioValue, "2500")
	wantDec(t, "DayChange", s.DayChange, "25")
	if len(s.Gaps) != 1 || s.Gaps[0].Source != "finam" || s.Gaps[0].At.IsZero() {
		t.Fatalf("Gaps = %+v", s.Gaps)
	}
	if err := s.CheckRecordable(); err != nil {
		t.Errorf("сегодняшние данные можно записывать: %v", err)
	}

	// Данные за прошлый день: в «за сегодня» не входят, в файлы не пишутся.
	c.parts[1].at = time.Now().AddDate(0, 0, -1)
	s, err = c.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantDec(t, "PortfolioValue", s.PortfolioValue, "2500")
	wantDec(t, "DayChange", s.DayChange, "20")
	wantDec(t, "Realty day", s.RealtyHoldings[0].DayChange, "0")
	wantDec(t, "исходные данные", fin.part.Positions[0].DayChange, "5")

	path := filepath.Join(t.TempDir(), "registry.md")
	if err := os.WriteFile(path, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if UpdateRegistryFile(t.Context(), path, s, dec(t, "0")) == nil {
		t.Error("устаревший срез не должен попасть в реестр")
	}
	if UpdatePortfolioFile(t.Context(), path, s, &Meta{}) == nil {
		t.Error("устаревший срез не должен попасть в таблицы долей")
	}
	if got, _ := os.ReadFile(path); string(got) != "\n" {
		t.Errorf("файл изменился: %q", got)
	}
}

// Источник не ответил ни разу: показываем остальное, но не записываем; когда
// оживёт — кеш просит пересобрать справку и выплаты.
func TestCacheSourceMissingFromStart(t *testing.T) {
	tbank, fin := fakeSources(t)
	fin.err = errors.New("HTTP 401")
	c := NewCache(NewCollector(nil, tbank, fin))

	if !c.refreshSnapshot(t.Context()) {
		t.Error("первый срез: ожидалось true")
	}
	c.refreshDividends(t.Context())
	s, _, err := c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	wantDec(t, "PortfolioValue", s.PortfolioValue, "1000")
	if s.CheckRecordable() == nil {
		t.Error("неполный срез нельзя записывать")
	}
	if w := sourceWarnings(SourceIssues(s, Payouts{Missing: []string{"finam"}})); len(w) != 1 || w[0] != "Финам не отвечает: данных нет, суммы неполные" {
		t.Errorf("предупреждения = %q", w)
	}
	divs, _, err := c.Dividends()
	if err != nil {
		t.Fatal(err)
	}
	wantDec(t, "Dividends", divs.Total, "100")
	if _, err := c.CompleteDividends(); err == nil {
		t.Error("неполные выплаты нельзя записывать")
	}
	if c.refreshSnapshot(t.Context()) {
		t.Error("ничего не появилось: ожидалось false")
	}

	fin.err = nil
	if !c.refreshSnapshot(t.Context()) {
		t.Error("источник ожил: ожидалось true")
	}
	c.refreshDividends(t.Context())
	divs, err = c.CompleteDividends()
	if err != nil {
		t.Fatal(err)
	}
	wantDec(t, "Dividends", divs.Total, "107")
}

// Один накопительный счёт из конфига портфелем не считается.
func TestCollectorAllBrokersDown(t *testing.T) {
	tbank, _ := fakeSources(t)
	tbank.err = errors.New("dns")
	c := NewCollector(nil, tbank, NewSavingsSource(dec(t, "500")))
	if _, err := c.Snapshot(t.Context()); err == nil {
		t.Error("ожидалась ошибка без данных брокеров")
	}
}
