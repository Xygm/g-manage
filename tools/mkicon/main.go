//go:build ignore

// mkicon 把应用图标原图 assets/icon.png（1024px 正方形、圆角外透明）缩成各平台要的图标。
// 用法：在仓库根目录 go run tools/mkicon/main.go <输出目录>，输出三份：
//   - icon_1024.png：macOS 原图（四周按 macOS 图标网格留白 10%，垫一层阴影），build_mac.sh 缩成 icns；
//   - app.ico：Windows 图标（原图铺满，内含 16～256px 各尺寸），build.sh 用 windres 编进 exe；
//   - app.syso：Windows x64 COFF 资源对象（直接内嵌 .rsrc 图标节），无 windres 环境可直接由 go build 链接进 exe。
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
)

const (
	source = "assets/icon.png"

	icoReserved             = 0
	icoTypeIcon             = 1
	icoHeaderSize           = 6
	icoCountOff             = 4
	icoDirEntrySize         = 16
	icoEntryBytesOff        = 8
	icoEntryDataOff         = 12
	icoGroupEntryPrefixSize = 12

	winIconResourceID = 1 // 对应 ui_windows.go 的 appIconID
	winRTIcon         = 3
	winRTGroupIcon    = 14
	winLangENUS       = 0x0409

	rsrcDirHeaderSize  = 16
	rsrcDirIDCountOff  = 14
	rsrcDirEntrySize   = 8
	rsrcDataEntrySize  = 16
	rsrcDataAlign      = 8
	rsrcSubdirBit      = 0x80000000
	rsrcRootTypeCount  = 2
	rsrcGroupIconCount = 1

	coffMachineAMD64         = 0x8664
	coffRelAMD64Addr32NB     = 0x0003
	coffSymClassStatic       = 3
	coffSecInitDataRead      = 0x40000040
	coffFileHeaderSize       = 20
	coffSectionHeaderSize    = 40
	coffRelocEntrySize       = 10
	coffSectionNameSize      = 8
	coffEmptyStringTableSize = 4
	coffSectionCount         = 1
	coffSymbolCount          = 1
	coffRsrcSectionNumber    = 1
	coffRsrcSectionName      = ".rsrc"
)

// downscale 用面积平均把正方形原图缩到 n×n（按 alpha 预乘，透明边缘不发黑）。
func downscale(src *image.NRGBA, n int) *image.NRGBA {
	size := src.Bounds().Dx()
	f := float64(size) / float64(n)
	dst := image.NewNRGBA(image.Rect(0, 0, n, n))
	for y := range n {
		y0, y1 := float64(y)*f, float64(y+1)*f
		for x := range n {
			x0, x1 := float64(x)*f, float64(x+1)*f
			var r, g, b, a float64
			for sy := int(y0); sy < int(math.Ceil(y1)) && sy < size; sy++ {
				wy := math.Min(y1, float64(sy+1)) - math.Max(y0, float64(sy))
				for sx := int(x0); sx < int(math.Ceil(x1)) && sx < size; sx++ {
					w := wy * (math.Min(x1, float64(sx+1)) - math.Max(x0, float64(sx)))
					p := src.NRGBAAt(sx, sy)
					pa := float64(p.A) * w
					r, g, b, a = r+float64(p.R)*pa, g+float64(p.G)*pa, b+float64(p.B)*pa, a+pa
				}
			}
			if a == 0 {
				continue
			}
			dst.SetNRGBA(x, y, color.NRGBA{uint8(r/a + 0.5), uint8(g/a + 0.5), uint8(b/a + 0.5), uint8(a/(f*f) + 0.5)})
		}
	}
	return dst
}

// boxBlur 对 n×n 的值做一次半径 r 的水平 + 垂直盒式模糊，连做三次近似高斯。
func boxBlur(v []float64, n, r int) {
	tmp := make([]float64, len(v))
	for range 3 {
		for pass := range 2 {
			for i := range n {
				for j := range n {
					var s float64
					for k := j - r; k <= j+r; k++ {
						if k < 0 || k >= n {
							continue
						}
						if pass == 0 {
							s += v[i*n+k]
						} else {
							s += v[k*n+i]
						}
					}
					if pass == 0 {
						tmp[i*n+j] = s / float64(2*r+1)
					} else {
						tmp[j*n+i] = s / float64(2*r+1)
					}
				}
			}
			copy(v, tmp)
		}
	}
}

// macIcon 把原图缩到 80% 放在 1024 画布中央，下面垫一层略向下偏的柔和阴影。
func macIcon(src *image.NRGBA) *image.NRGBA {
	const n, inset, offY, blur = 1024, 102, 12, 12
	body := downscale(src, n-2*inset)
	sh := make([]float64, n*n)
	for y := range n - 2*inset {
		for x := range n - 2*inset {
			if yy := y + inset + offY; yy < n {
				sh[yy*n+x+inset] = float64(body.NRGBAAt(x, y).A) / 255
			}
		}
	}
	boxBlur(sh, n, blur)
	dst := image.NewNRGBA(image.Rect(0, 0, n, n))
	for i, s := range sh {
		dst.Pix[i*4+3] = uint8(0.30*s*255 + 0.5)
	}
	draw.Draw(dst, body.Bounds().Add(image.Pt(inset, inset)), body, image.Point{}, draw.Over)
	return dst
}

// writeICO 把各尺寸图标以 PNG 形式打成一个 .ico（Windows Vista 起支持 PNG 条目），并返回字节内容。
func writeICO(path string, src *image.NRGBA, sizes []int) ([]byte, error) {
	var images [][]byte
	for _, s := range sizes {
		var buf bytes.Buffer
		if err := png.Encode(&buf, downscale(src, s)); err != nil {
			return nil, err
		}
		images = append(images, buf.Bytes())
	}
	var out bytes.Buffer
	le := binary.LittleEndian
	out.Write(le.AppendUint16(nil, icoReserved))        // 保留
	out.Write(le.AppendUint16(nil, icoTypeIcon))        // 类型：图标
	out.Write(le.AppendUint16(nil, uint16(len(sizes)))) // 条目数
	offset := icoHeaderSize + icoDirEntrySize*len(sizes)
	for i, s := range sizes {
		dim := byte(s) // 256 记作 0
		out.Write([]byte{dim, dim, 0, 0})
		out.Write(le.AppendUint16(nil, 1))  // 色彩平面
		out.Write(le.AppendUint16(nil, 32)) // 每像素位数
		out.Write(le.AppendUint32(nil, uint32(len(images[i]))))
		out.Write(le.AppendUint32(nil, uint32(offset)))
		offset += len(images[i])
	}
	for _, img := range images {
		out.Write(img)
	}
	data := out.Bytes()
	return data, os.WriteFile(path, data, 0o644)
}

func alignUp(n, align int) int {
	return (n + align - 1) &^ (align - 1)
}

// parseICOBlobs 解析 .ico 目录，返回各尺寸图像数据与末尾追加的 RT_GROUP_ICON 数据块。
func parseICOBlobs(icoData []byte) (int, [][]byte, error) {
	le := binary.LittleEndian
	if len(icoData) < icoHeaderSize {
		return 0, nil, fmt.Errorf("无效的 ico 数据")
	}
	count := int(le.Uint16(icoData[icoCountOff:icoHeaderSize]))
	if count == 0 || len(icoData) < icoHeaderSize+count*icoDirEntrySize {
		return 0, nil, fmt.Errorf("无效的 ico 目录项数量：%d", count)
	}

	var grp bytes.Buffer
	grp.Write(le.AppendUint16(nil, icoReserved))
	grp.Write(le.AppendUint16(nil, icoTypeIcon))
	grp.Write(le.AppendUint16(nil, uint16(count)))

	blobs := make([][]byte, 0, count+1)
	for i := range count {
		entryOff := icoHeaderSize + i*icoDirEntrySize
		entry := icoData[entryOff : entryOff+icoDirEntrySize]
		size := int(le.Uint32(entry[icoEntryBytesOff:icoEntryDataOff]))
		off := int(le.Uint32(entry[icoEntryDataOff:icoDirEntrySize]))
		if off < 0 || size <= 0 || off+size > len(icoData) {
			return 0, nil, fmt.Errorf("ico 第 %d 项偏移越界", i)
		}
		blobs = append(blobs, icoData[off:off+size])
		grp.Write(entry[:icoGroupEntryPrefixSize])
		grp.Write(le.AppendUint16(nil, uint16(i+1)))
	}
	blobs = append(blobs, grp.Bytes())
	return count, blobs, nil
}

// buildRsrcSection 构建 Windows PE .rsrc 三级资源目录树（类型 -> 资源 ID -> 语言）与数据区，
// 返回 .rsrc 节字节流与需做 ADDR32NB 重定位的数据项偏移列表。
func buildRsrcSection(iconCount int, blobs [][]byte) ([]byte, []uint32) {
	le := binary.LittleEndian
	dirRootOff := 0
	dirIconOff := dirRootOff + rsrcDirHeaderSize + rsrcRootTypeCount*rsrcDirEntrySize
	dirGroupOff := dirIconOff + rsrcDirHeaderSize + iconCount*rsrcDirEntrySize
	langStartOff := dirGroupOff + rsrcDirHeaderSize + rsrcGroupIconCount*rsrcDirEntrySize
	langDirSize := rsrcDirHeaderSize + rsrcDirEntrySize
	dataEntriesOff := langStartOff + len(blobs)*langDirSize
	rawStartOff := alignUp(dataEntriesOff+len(blobs)*rsrcDataEntrySize, rsrcDataAlign)

	blobOffsets := make([]uint32, len(blobs))
	cur := rawStartOff
	for i, b := range blobs {
		blobOffsets[i] = uint32(cur)
		cur = alignUp(cur+len(b), rsrcDataAlign)
	}

	rsrc := make([]byte, cur)
	writeDir := func(off int, ids []uint32, targets []uint32) {
		le.PutUint16(rsrc[off+rsrcDirIDCountOff:off+rsrcDirHeaderSize], uint16(len(ids)))
		for i, id := range ids {
			e := off + rsrcDirHeaderSize + i*rsrcDirEntrySize
			le.PutUint32(rsrc[e:e+4], id)
			le.PutUint32(rsrc[e+4:e+8], targets[i])
		}
	}

	writeDir(dirRootOff,
		[]uint32{winRTIcon, winRTGroupIcon},
		[]uint32{rsrcSubdirBit | uint32(dirIconOff), rsrcSubdirBit | uint32(dirGroupOff)},
	)

	iconIDs := make([]uint32, iconCount)
	iconLangTargets := make([]uint32, iconCount)
	for i := range iconCount {
		iconIDs[i] = uint32(i + 1)
		iconLangTargets[i] = rsrcSubdirBit | uint32(langStartOff+i*langDirSize)
	}
	writeDir(dirIconOff, iconIDs, iconLangTargets)

	groupLangOff := langStartOff + iconCount*langDirSize
	writeDir(dirGroupOff, []uint32{winIconResourceID}, []uint32{rsrcSubdirBit | uint32(groupLangOff)})

	relocs := make([]uint32, 0, len(blobs))
	for i, b := range blobs {
		langOff := langStartOff + i*langDirSize
		dataEntryOff := dataEntriesOff + i*rsrcDataEntrySize
		writeDir(langOff, []uint32{winLangENUS}, []uint32{uint32(dataEntryOff)})
		le.PutUint32(rsrc[dataEntryOff:dataEntryOff+4], blobOffsets[i])
		le.PutUint32(rsrc[dataEntryOff+4:dataEntryOff+8], uint32(len(b)))
		relocs = append(relocs, uint32(dataEntryOff))
		copy(rsrc[blobOffsets[i]:], b)
	}
	return rsrc, relocs
}

// encodeAMD64COFF 将 .rsrc 节与重定位项打包为标准 Windows x64 COFF 对象字节流。
func encodeAMD64COFF(rsrc []byte, relocs []uint32) []byte {
	le := binary.LittleEndian
	rawDataOff := uint32(coffFileHeaderSize + coffSectionHeaderSize)
	relocOff := rawDataOff + uint32(len(rsrc))
	symTableOff := relocOff + uint32(len(relocs)*coffRelocEntrySize)

	var coff bytes.Buffer
	// IMAGE_FILE_HEADER (20 bytes)
	coff.Write(le.AppendUint16(nil, coffMachineAMD64))
	coff.Write(le.AppendUint16(nil, coffSectionCount))
	coff.Write(le.AppendUint32(nil, 0))
	coff.Write(le.AppendUint32(nil, symTableOff))
	coff.Write(le.AppendUint32(nil, coffSymbolCount))
	coff.Write(le.AppendUint16(nil, 0))
	coff.Write(le.AppendUint16(nil, 0))

	// IMAGE_SECTION_HEADER (40 bytes)
	var secName [coffSectionNameSize]byte
	copy(secName[:], coffRsrcSectionName)
	coff.Write(secName[:])
	coff.Write(le.AppendUint32(nil, 0))
	coff.Write(le.AppendUint32(nil, 0))
	coff.Write(le.AppendUint32(nil, uint32(len(rsrc))))
	coff.Write(le.AppendUint32(nil, rawDataOff))
	coff.Write(le.AppendUint32(nil, relocOff))
	coff.Write(le.AppendUint32(nil, 0))
	coff.Write(le.AppendUint16(nil, uint16(len(relocs))))
	coff.Write(le.AppendUint16(nil, 0))
	coff.Write(le.AppendUint32(nil, coffSecInitDataRead))

	// .rsrc raw data + relocations + symbol table + empty string table
	coff.Write(rsrc)
	for _, rvaFieldOff := range relocs {
		coff.Write(le.AppendUint32(nil, rvaFieldOff))
		coff.Write(le.AppendUint32(nil, 0))
		coff.Write(le.AppendUint16(nil, coffRelAMD64Addr32NB))
	}
	coff.Write(secName[:])
	coff.Write(le.AppendUint32(nil, 0))
	coff.Write(le.AppendUint16(nil, coffRsrcSectionNumber))
	coff.Write(le.AppendUint16(nil, 0))
	coff.WriteByte(coffSymClassStatic)
	coff.WriteByte(0)
	coff.Write(le.AppendUint32(nil, coffEmptyStringTableSize))
	return coff.Bytes()
}

// writeAMD64SYSO 把 .ico 打包成 Windows x64 COFF 资源对象（.syso），无需外部 windres 即可让 go build 内嵌应用图标。
func writeAMD64SYSO(path string, icoData []byte) error {
	iconCount, blobs, err := parseICOBlobs(icoData)
	if err != nil {
		return err
	}
	rsrc, relocs := buildRsrcSection(iconCount, blobs)
	return os.WriteFile(path, encodeAMD64COFF(rsrc, relocs), 0o644)
}

func main() {
	out := "."
	if len(os.Args) > 1 {
		out = os.Args[1]
	}
	f, err := os.Open(source)
	if err != nil {
		log.Fatal(err)
	}
	decoded, err := png.Decode(f)
	f.Close()
	if err != nil {
		log.Fatal(err)
	}
	if b := decoded.Bounds(); b.Dx() != b.Dy() {
		log.Fatalf("%s 必须是正方形，现在是 %dx%d", source, b.Dx(), b.Dy())
	}
	src := image.NewNRGBA(decoded.Bounds())
	draw.Draw(src, src.Bounds(), decoded, decoded.Bounds().Min, draw.Src)

	if err := os.MkdirAll(out, 0o755); err != nil {
		log.Fatal(err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, macIcon(src)); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(out, "icon_1024.png"), buf.Bytes(), 0o644); err != nil {
		log.Fatal(err)
	}
	icoData, err := writeICO(filepath.Join(out, "app.ico"), src, []int{16, 20, 24, 32, 40, 48, 64, 128, 256})
	if err != nil {
		log.Fatal(err)
	}
	if err := writeAMD64SYSO(filepath.Join(out, "app.syso"), icoData); err != nil {
		log.Fatal(err)
	}
}
