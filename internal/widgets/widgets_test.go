package widgets

import (
	"context"
	"testing"
	"time"

	"github.com/farravid/farranest/internal/outbound"
	"github.com/farravid/farranest/internal/secrets"
	"github.com/farravid/farranest/internal/settings"
	"github.com/farravid/farranest/internal/store"
)

// A new name for the place shows at once, with the forecast already read.
func TestWeatherLabelDoesNotWaitForTheCache(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := secrets.New(secrets.Keys{Seal: [32]byte{1}})
	set, err := settings.Load(ctx, st, box, "tcp://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := set.Update(ctx, func(a *settings.All) error {
		a.Weather = settings.Weather{Enabled: true, Latitude: 1, Longitude: 2, Units: "metric", Label: "Village"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := &Weather{Settings: set, Out: outbound.New(), at: time.Now(), key: "1.000000,2.000000,metric",
		cache: WeatherData{Available: true, Label: "Home", Current: &WeatherNow{Temp: 21}}}
	if d := w.Get(ctx); d.Label != "Village" || d.Current == nil || d.Current.Temp != 21 {
		t.Fatalf("got %+v", d)
	}
}
