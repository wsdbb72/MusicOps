package dsttest

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestDFFIndexAndCRC(t *testing.T) {
	f := Format{1, 44100 * 64}
	n := f.FrameBytes()
	data := make([]byte, 2*n)
	// 第一帧的消息多项式为 1，x³² 除以生成多项式的余数为 0x80000011。
	data[n-1] = 1
	file, err := DSTDFF(f, data, DFFOptions{
		Frames: []FrameOptions{{Uncompressed: true}}, Index: true, CRC: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	index := bytes.Index(file, []byte("DSTI"))
	if index < 0 || len(file)-index != 12+2*12 || binary.BigEndian.Uint64(file[index+4:]) != 24 {
		t.Fatal("缺少两项 DSTI 索引")
	}
	for i, wantCRC := range []uint32{0x80000011, 0} {
		entry := file[index+12*(i+1):]
		pos := binary.BigEndian.Uint64(entry)
		size := binary.BigEndian.Uint32(entry[8:])
		if size != uint32(n+1) || pos < 12 || pos > uint64(index-n-18) {
			t.Fatalf("第 %d 个索引范围不符：%d + %d", i, pos, size)
		}
		if string(file[pos-12:pos-8]) != "DSTF" || binary.BigEndian.Uint64(file[pos-8:pos]) != uint64(size) {
			t.Fatalf("第 %d 项没有指向 DSTF 负载", i)
		}
		end := pos + uint64(size)
		if file[pos] != 0 || !bytes.Equal(file[pos+1:end], data[i*n:(i+1)*n]) || file[end] != 0 {
			t.Fatalf("第 %d 帧负载或对齐错误", i)
		}
		crc := file[end+1 : end+17]
		if string(crc[:4]) != "DSTC" || binary.BigEndian.Uint64(crc[4:12]) != 4 || binary.BigEndian.Uint32(crc[12:]) != wantCRC {
			t.Fatalf("第 %d 帧 CRC 块错误：%x", i, crc)
		}
	}
}
