package portfolio

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tinvest/internal/finam"
	"tinvest/internal/tinvest"
)

// finam401 — настоящая ошибка клиента Финама на отвергнутый секрет.
func finam401(t *testing.T) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := NewFinamSource(finam.NewClient("dead", finam.WithBaseURL(srv.URL))).Portfolio(t.Context())
	if err == nil {
		t.Fatal("ожидалась ошибка 401")
	}
	return err
}

func TestHealth(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		neverOK bool
		after   time.Duration
		want    HealthReason
	}{
		{name: "всё живо", after: time.Minute},
		{name: "токен Финама, рано", err: finam401(t), after: 2 * time.Minute},
		{name: "токен Финама", err: finam401(t), after: 4 * time.Minute, want: ReasonTokenRejected},
		{name: "токен мёртв со старта", err: finam401(t), neverOK: true, after: 4 * time.Minute, want: ReasonTokenRejected},
		{name: "токен Т-Банка", err: &tinvest.APIError{Status: http.StatusUnauthorized}, after: 4 * time.Minute, want: ReasonTokenRejected},
		{name: "ночной сбой", err: errors.New("HTTP 500"), after: 10 * time.Minute},
		{name: "долгий сбой", err: errors.New("HTTP 500"), after: 31 * time.Minute, want: ReasonSourceDown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tbank, fin := fakeSources(t)
			c := NewCache(NewCollector(&fakeRef{}, tbank, fin))
			if !tt.neverOK {
				c.refreshSnapshot(t.Context())
			}
			fin.err = tt.err
			c.refreshSnapshot(t.Context())

			now := time.Now().Add(tt.after)
			c.triedAt = now // фоновый цикл жив, проверяем только источник
			got := c.Health(now)
			if tt.want == "" {
				if len(got) != 0 {
					t.Errorf("Health = %+v, ожидалось пусто", got)
				}
				return
			}
			if len(got) != 1 || got[0].Reason != tt.want || got[0].Title != "Финам" {
				t.Errorf("Health = %+v, ожидалось %s у Финама", got, tt.want)
			}

			fin.err = nil
			c.refreshSnapshot(t.Context())
			if got := c.Health(time.Now()); len(got) != 0 {
				t.Errorf("после восстановления Health = %+v", got)
			}
		})
	}
}

// Фоновый цикл завис: источники в порядке, но новых попыток нет.
func TestHealthStalled(t *testing.T) {
	c := NewCache(nil) // первая попытка ещё не закончилась
	if got := c.Health(time.Now()); len(got) != 0 {
		t.Errorf("на старте Health = %+v", got)
	}
	if got := c.Health(time.Now().Add(16 * time.Minute)); len(got) != 1 || got[0].Reason != ReasonSnapshotStalled {
		t.Errorf("Health = %+v, ожидалось %s", got, ReasonSnapshotStalled)
	}
}
