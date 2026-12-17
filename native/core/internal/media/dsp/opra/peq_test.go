package opra_test

import (
	"testing"

	"github.com/wsdbb72/MusicOps/native/core/internal/media/dsp/opra"
	"github.com/wsdbb72/MusicOps/native/core/internal/media/dsp/peq"
)

func TestMappedEQConvertsToPEQDesign(t *testing.T) {
	catalog := sampleCatalog(t, -6, []opra.SourceBand{
		{Type: "peak_dip", Frequency: 105, GainDB: 6.5, Q: 0.7},
		{Type: "low_shelf", Frequency: 120, GainDB: 2, Q: 0.71},
		{Type: "high_shelf", Frequency: 8000, GainDB: -3, Q: 0.71},
		{Type: "high_pass", Frequency: 20, Slope: 24},
		{Type: "band_stop", Frequency: 3000, Q: 2},
	})
	mapped, ok := catalog.MapEQ("eq")
	if !ok {
		t.Fatal("missing mapped EQ")
	}
	var sections []peq.Section
	for _, band := range mapped.PEQBands() {
		sections = append(sections, peq.Design(band, 48000)...)
	}
	if len(sections) == 0 {
		t.Fatal("expected PEQ sections")
	}
	filter := peq.NewIIR(1, sections, mapped.PreampDB)
	if filter == nil {
		t.Fatal("expected IIR filter")
	}

	imported, err := opra.ParseText("Preamp: -3 dB\nFilter 1: ON PK Fc 1000 Hz Gain 2 dB Q 1\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := imported.PEQBands(); len(got) != 1 || got[0].Type != peq.Peaking || got[0].GainDB != 2 {
		t.Fatalf("unexpected imported PEQ bands: %+v", got)
	}
}
