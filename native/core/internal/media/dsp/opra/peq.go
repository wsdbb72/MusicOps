package opra

import "github.com/wsdbb72/MusicOps/native/core/internal/media/dsp/peq"

// PEQBand 把 OPRA 的映射段转换为 peq 包的算法段参数。
func PEQBand(band Band) peq.Band {
	return peq.Band{
		Type: band.Type, FreqHz: band.FreqHz, GainDB: band.GainDB,
		Q: band.Q, SlopeDB: band.SlopeDB,
	}
}

// PEQBands 把一次映射结果转换为可用于 peq.Design/peq.NewIIR 的段列表。
func (m MappedEQ) PEQBands() []peq.Band {
	bands := make([]peq.Band, 0, len(m.Bands))
	for _, band := range m.Bands {
		bands = append(bands, PEQBand(band))
	}
	return bands
}

// PEQBands 把导入文本解析出的段转换为 peq 包的算法段参数。
func (r ImportResult) PEQBands() []peq.Band {
	bands := make([]peq.Band, 0, len(r.Bands))
	for _, band := range r.Bands {
		bands = append(bands, PEQBand(band))
	}
	return bands
}
