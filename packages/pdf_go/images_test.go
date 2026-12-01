package pdfextractor

import (
	"bytes"
	"compress/zlib"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestIndexedDecodeUsesPaletteIndices(t *testing.T) {
	p, err := openPDF(simplePDF(""), Options{}.normalized())
	if err != nil {
		t.Fatal(err)
	}
	s := &stream{dict: dict{"BitsPerComponent": float64(2), "ColorSpace": array{name("Indexed"), name("DeviceRGB"), float64(3), literal([]byte{255, 0, 0, 0, 255, 0, 0, 0, 255, 255, 255, 255})}, "Decode": array{float64(3), float64(0)}}}
	img, err := p.raster(s, []byte{0x30}, 2, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := color.NRGBAModel.Convert(img.At(0, 0)); got != (color.NRGBA{255, 255, 255, 255}) {
		t.Fatalf("index 0 maps to 3: %v", got)
	}
	if got := color.NRGBAModel.Convert(img.At(1, 0)); got != (color.NRGBA{255, 0, 0, 255}) {
		t.Fatalf("index 3 maps to 0: %v", got)
	}
}

func TestJPEGDecodeAndScaledSoftMask(t *testing.T) {
	p, err := openPDF(simplePDF(""), Options{}.normalized())
	if err != nil {
		t.Fatal(err)
	}
	gray := image.NewGray(image.Rect(0, 0, 8, 8))
	for i := range gray.Pix {
		gray.Pix[i] = 64
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, gray, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	mask := &stream{dict: dict{"Width": float64(2), "Height": float64(1), "BitsPerComponent": float64(8), "ColorSpace": name("DeviceGray")}, raw: []byte{0, 128}}
	s := &stream{dict: dict{"Width": float64(8), "Height": float64(8), "Filter": name("DCTDecode"), "ColorSpace": name("DeviceGray"), "Decode": array{float64(1), float64(0)}, "SMask": mask}, raw: encoded.Bytes()}
	if _, err := p.image(s, 1); err != nil {
		t.Fatal(err)
	}
	if p.out.Assets[0].MediaType != "image/png" {
		t.Fatal("masked JPEG was not converted")
	}
	img, err := png.Decode(bytes.NewReader(p.out.Assets[0].Data))
	if err != nil {
		t.Fatal(err)
	}
	left := color.NRGBAModel.Convert(img.At(0, 0)).(color.NRGBA)
	right := color.NRGBAModel.Convert(img.At(7, 0)).(color.NRGBA)
	if left.A != 0 || right.A != 128 || right.R < 190 || right.R > 192 {
		t.Fatalf("mask/decode: %v %v", left, right)
	}
}

func TestNoImageAssetsStillValidatesImages(t *testing.T) {
	p, err := openPDF(simplePDF(""), Options{NoImageAssets: true}.normalized())
	if err != nil {
		t.Fatal(err)
	}
	gray := dict{"Width": float64(2), "Height": float64(1), "BitsPerComponent": float64(8), "ColorSpace": name("DeviceGray")}
	if id, err := p.image(&stream{dict: gray, raw: []byte{0, 128}}, 1); err != nil || id != "" || len(p.out.Assets) != 0 {
		t.Fatalf("valid image: %q %v %d", id, err, len(p.out.Assets))
	}
	// An image the default path rejects must stay rejected, or the page
	// would gain an image block that the default output does not have.
	if _, err := p.image(&stream{dict: gray, raw: []byte{0}}, 1); err == nil {
		t.Fatal("truncated image was accepted")
	}
}

func TestNoImageAssetsAcceptsWhatDecodingAccepts(t *testing.T) {
	var flate bytes.Buffer
	z := zlib.NewWriter(&flate)
	z.Write([]byte{0x55, 0xaa})
	z.Close()
	with := func(d dict, extra dict) dict {
		out := dict{"Width": float64(8), "Height": float64(2), "BitsPerComponent": float64(1), "ColorSpace": name("DeviceGray")}
		for k, v := range d {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	cases := map[string]*stream{
		"flate":       {with(dict{"Filter": name("FlateDecode")}, nil), flate.Bytes()},
		"stencil":     {with(dict{"ImageMask": true}, dict{"ColorSpace": nil}), []byte{1, 2}},
		"jbig2":       {with(dict{"Filter": name("JBIG2Decode")}, nil), []byte{1, 2}},
		"jpx":         {with(dict{"Filter": name("JPXDecode")}, nil), []byte{1, 2}},
		"bad jpeg":    {with(dict{"Filter": name("DCTDecode")}, nil), []byte{1, 2}},
		"chain":       {with(dict{"Filter": array{name("JBIG2Decode"), name("FlateDecode")}}, nil), []byte{1, 2}},
		"bit depth":   {with(dict{"BitsPerComponent": float64(3)}, nil), []byte{1, 2, 3}},
		"color space": {with(dict{"ColorSpace": name("Lab")}, nil), []byte{1, 2}},
		"fax size":    {with(dict{"Filter": name("CCITTFaxDecode"), "DecodeParms": dict{"Columns": float64(9)}}, nil), []byte{1, 2}},
		"bad mask":    {with(dict{"SMask": &stream{dict{"Width": float64(1), "Height": float64(1), "BitsPerComponent": float64(8), "Filter": name("JBIG2Decode")}, []byte{0}}}, nil), []byte{1, 2}},
	}
	for label, s := range cases {
		decoding, _ := openPDF(simplePDF(""), Options{}.normalized())
		checking, _ := openPDF(simplePDF(""), Options{NoImageAssets: true}.normalized())
		_, want := decoding.image(s, 1)
		_, got := checking.image(s, 1)
		if (want == nil) != (got == nil) {
			t.Errorf("%s: decoding error %v, checking error %v", label, want, got)
		}
	}
}
