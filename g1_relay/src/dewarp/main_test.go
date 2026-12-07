package main

import (
	"bytes"
	"testing"
)

var cameraLens = calibration{180, 101, 174, 80, true}

func TestFittedProjectionRetainsVerticalEdges(t *testing.T) {
	g := geometry{width: 160, height: 90, chroma: "420mpeg2"}
	p := g.planes()[0]
	fitted := makeMap(g, p, cameraLens)
	for index, point := range fitted {
		if point.x == -32768 {
			t.Fatalf("vertical fitting left a hole at pixel %d", index)
		}
	}
	baseline := cameraLens
	baseline.FitVerticalEdges = false
	unfitted := makeMap(g, p, baseline)
	if unfitted[0].x != -32768 || fitted[0].x == -32768 {
		t.Fatal("expected the edge fit to bring the wide-angle corner into the source")
	}
}

func TestFrameHeadersAndDimensions(t *testing.T) {
	header := []byte("YUV4MPEG2 W320 H180 F15:1 Ip C420mpeg2\n")
	frame := []byte("FRAME XTEST=retained\n")
	source := append(bytes.Clone(header), frame...)
	pixels := bytes.Repeat([]byte{100}, 320*180*3/2)
	source = append(source, pixels...)
	source = append(source, frame...)
	source = append(source, pixels...)
	var destination bytes.Buffer
	if err := transform(bytes.NewReader(source), &destination, cameraLens); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(destination.Bytes(), source) {
		t.Fatal("projection changed the video header, frame markers, frame size, or flat color")
	}
}
