package portfolio

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"tinvest/internal/tinvest"
)

// roundStep — до какого шага округляется доходность в реестре.
const roundStep = 1000

// registryEntry — одна запись реестра в формате inline-полей Dataview.
type registryEntry struct {
	date      string
	income    tinvest.Dec
	stock     tinvest.Dec
	gold      tinvest.Dec
	dividends tinvest.Dec
	realty    tinvest.Dec
}

// newRegistryEntry строит запись из среза и суммы дивидендов, полученных к этой
// дате. Дивиденды приходят деньгами и в доходность позиций не попадают, поэтому
// без них income занижал бы результат.
func newRegistryEntry(s *Snapshot, dividends tinvest.Dec) registryEntry {
	stock := s.StockYield.CeilTo(roundStep)
	gold := s.GoldYield.CeilTo(roundStep)
	divs := dividends.CeilTo(roundStep)
	realty := s.RealtyYield.CeilTo(roundStep)
	return registryEntry{
		date: s.Date.Format("2006-01-02"),
		// income считаем от уже округлённых слагаемых, иначе в файле
		// нарушится инвариант income = stock + gold + dividends + realty.
		income:    stock.Add(gold).Add(divs).Add(realty),
		stock:     stock,
		gold:      gold,
		dividends: divs,
		realty:    realty,
	}
}

// render печатает поля в фиксированном порядке: dataviewjs в волте разбирает
// блок текстом по номерам строк (date→income→stock→gold), поэтому новые поля
// (dividends, затем realty) приписаны в конец — иначе сломаются графики.
func (e registryEntry) render() []string {
	return []string{
		"- date:: " + e.date,
		"  income:: " + e.income.String(0),
		"  stock:: " + e.stock.String(0),
		"  gold:: " + e.gold.String(0),
		"  dividends:: " + e.dividends.String(0),
		"  realty:: " + e.realty.String(0),
	}
}

// UpdateRegistryFile добавляет запись в начало реестра. Как и файл долей,
// пишется через атомарную замену — файл живёт в синкающемся волте.
// dividends — полученные за всё время выплаты на момент среза.
func UpdateRegistryFile(ctx context.Context, path string, s *Snapshot, dividends tinvest.Dec) error {
	if err := s.CheckRecordable(); err != nil {
		return err
	}
	//nolint:gosec // путь берётся из доверенного env-конфига, не из пользовательского ввода
	content, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	entry := newRegistryEntry(s, dividends)
	updated := upsertEntry(string(content), entry)
	if updated == string(content) {
		slog.InfoContext(ctx, "registry entry already up to date", slog.String("date", entry.date))
		return nil
	}

	slog.InfoContext(ctx, "registry updated",
		slog.String("date", entry.date),
		slog.String("income", entry.income.String(0)),
		slog.String("stock", entry.stock.String(0)),
		slog.String("gold", entry.gold.String(0)),
		slog.String("dividends", entry.dividends.String(0)),
		slog.String("realty", entry.realty.String(0)),
	)

	return writeAtomic(path, []byte(updated))
}

// upsertEntry вставляет запись в начало списка. Если запись за эту дату уже
// есть, она заменяется на месте — повторный запуск в тот же день не плодит
// дубли и не переупорядочивает файл.
func upsertEntry(content string, e registryEntry) string {
	lines := strings.Split(content, "\n")
	block := e.render()

	if at := entryIndex(lines, e.date); at >= 0 {
		end := entryEnd(lines, at)
		out := append([]string{}, lines[:at]...)
		out = append(out, block...)
		out = append(out, lines[end:]...)
		return strings.Join(out, "\n")
	}

	// Вставляем перед первой существующей записью, сохраняя всё, что стоит
	// выше неё (в файле это ведущая пустая строка).
	at := firstEntryIndex(lines)
	if at < 0 {
		at = len(lines)
	}
	out := append([]string{}, lines[:at]...)
	out = append(out, block...)
	out = append(out, "")
	out = append(out, lines[at:]...)
	return strings.Join(out, "\n")
}

const datePrefix = "- date:: "

func firstEntryIndex(lines []string) int {
	for i, l := range lines {
		if strings.HasPrefix(l, datePrefix) {
			return i
		}
	}
	return -1
}

func entryIndex(lines []string, date string) int {
	want := datePrefix + date
	for i, l := range lines {
		if strings.TrimRight(l, " \t") == want {
			return i
		}
	}
	return -1
}

// entryEnd возвращает индекс за последней строкой записи, начинающейся на at.
// Запись — это строка date и следующие за ней строки полей с отступом.
func entryEnd(lines []string, at int) int {
	i := at + 1
	for i < len(lines) {
		l := lines[i]
		if strings.TrimSpace(l) == "" || strings.HasPrefix(l, datePrefix) {
			break
		}
		i++
	}
	return i
}
