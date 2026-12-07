package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

type calibration struct {
	InputHorizontal  float64 `json:"ih_fov"`
	InputVertical    float64 `json:"iv_fov"`
	OutputHorizontal float64 `json:"h_fov"`
	OutputVertical   float64 `json:"v_fov"`
	FitVerticalEdges bool    `json:"fit_vertical_edges"`
}

func (c calibration) valid() bool {
	for _, value := range []float64{c.InputHorizontal, c.InputVertical, c.OutputHorizontal, c.OutputVertical} {
		if !(value > 0 && value <= 360) {
			return false
		}
	}
	return c.OutputVertical < 180 && (!c.FitVerticalEdges ||
		(c.OutputHorizontal < min(180, c.InputHorizontal) && c.InputVertical < 180))
}

type geometry struct {
	width, height int
	chroma        string
	black         byte
}

func parseHeader(header string) (geometry, error) {
	fields := strings.Fields(header)
	if len(fields) == 0 || fields[0] != "YUV4MPEG2" {
		return geometry{}, errors.New("expected an 8-bit YUV4MPEG2 video stream")
	}
	g := geometry{chroma: "420jpeg", black: 16}
	for _, field := range fields[1:] {
		switch field[0] {
		case 'W':
			g.width, _ = strconv.Atoi(field[1:])
		case 'H':
			g.height, _ = strconv.Atoi(field[1:])
		case 'C':
			g.chroma = field[1:]
		case 'I':
			if field != "Ip" && field != "I?" {
				return geometry{}, errors.New("deinterlace the input before projection")
			}
		case 'X':
			if field == "XCOLORRANGE=FULL" {
				g.black = 0
			}
		}
	}
	if g.width < 2 || g.height < 2 || g.width > 8192 || g.height > 8192 || g.width*g.height > 16_777_216 {
		return geometry{}, errors.New("unsupported video dimensions")
	}
	switch g.chroma {
	case "mono", "444", "420", "420jpeg", "420mpeg2":
		return g, nil
	default:
		return geometry{}, fmt.Errorf("unsupported YUV4MPEG2 format %q; use 8-bit YUV420 or YUV444", g.chroma)
	}
}

type plane struct {
	width, height  int
	step           float64
	xPhase, yPhase float64
	black          byte
}

func (g geometry) planes() []plane {
	luma := plane{width: g.width, height: g.height, step: 1, black: g.black}
	if g.chroma == "mono" {
		return []plane{luma}
	}
	color := plane{width: g.width, height: g.height, step: 1, black: 128}
	if g.chroma != "444" {
		color.width, color.height = (g.width+1)/2, (g.height+1)/2
		color.step = 2
		color.yPhase = 0.5
		if g.chroma != "420mpeg2" {
			color.xPhase = 0.5
		}
	}
	return []plane{luma, color, color}
}

func transform(input io.Reader, output io.Writer, c calibration) error {
	in, out := bufio.NewReaderSize(input, 64*1024), bufio.NewWriterSize(output, 64*1024)
	header, err := in.ReadSlice('\n')
	if err != nil {
		return fmt.Errorf("read video header: %w", err)
	}
	g, err := parseHeader(string(header))
	if err != nil {
		return err
	}
	planes := g.planes()
	maps := make([][]samplePoint, len(planes))
	start := make([]int, len(planes)+1)
	for index, p := range planes {
		if index == 0 || p.step != planes[index-1].step {
			maps[index] = makeMap(g, p, c)
		} else {
			maps[index] = maps[index-1]
		}
		start[index+1] = start[index] + p.width*p.height
	}
	if _, err := out.Write(header); err != nil {
		return err
	}
	frameIn := make([]byte, start[len(planes)])
	frameOut := make([]byte, len(frameIn))
	workerCount := min(4, runtime.GOMAXPROCS(0))
	for {
		frameHeader, err := in.ReadSlice('\n')
		if err == io.EOF && len(frameHeader) == 0 {
			return out.Flush()
		}
		if err != nil {
			return fmt.Errorf("read frame header: %w", err)
		}
		if !strings.HasPrefix(string(frameHeader), "FRAME ") && string(frameHeader) != "FRAME\n" {
			return errors.New("invalid YUV4MPEG2 frame header")
		}
		if _, err := out.Write(frameHeader); err != nil {
			return err
		}
		if _, err := io.ReadFull(in, frameIn); err != nil {
			return fmt.Errorf("read video frame: %w", err)
		}
		var workers sync.WaitGroup
		for worker := range workerCount {
			workers.Add(1)
			go func() {
				defer workers.Done()
				for index, p := range planes {
					size := start[index+1] - start[index]
					lo := size * worker / workerCount
					hi := size * (worker + 1) / workerCount
					resample(frameOut[start[index]+lo:start[index]+hi], frameIn[start[index]:start[index+1]], maps[index][lo:hi], p)
				}
			}()
		}
		workers.Wait()
		if _, err := out.Write(frameOut); err != nil {
			return err
		}
		if err := out.Flush(); err != nil {
			return err
		}
	}
}

func main() {
	config := flag.String("calibration", "cylindrical.json", "G1 lens field-of-view and edge-fitting calibration")
	flag.Parse()
	raw, err := os.ReadFile(*config)
	var c calibration
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	if err == nil && !c.valid() {
		err = errors.New("invalid G1 cylindrical calibration")
	}
	if err == nil {
		err = transform(os.Stdin, os.Stdout, c)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
