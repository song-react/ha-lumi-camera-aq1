package main

import "math"

const phases = 256
const coefficientScale = 2048

type samplePoint struct {
	x, y   int16
	xPhase uint16
	yPhase uint16
}

var lanczosWeights = lanczosTable()

func lanczosTable() [phases + 1][4]int16 {
	var table [phases + 1][4]int16
	for phase := 0; phase <= phases; phase++ {
		var weights [4]float64
		var total float64
		for tap := range weights {
			radians := math.Pi * (float64(phase)/phases - float64(tap-1))
			weight := 1.0
			if radians != 0 {
				weight = math.Sin(radians) * math.Sin(radians/2) / (radians * radians / 2)
			}
			weights[tap] = weight
			total += weight
		}
		var sum int16
		for tap, weight := range weights {
			table[phase][tap] = int16(math.Round(coefficientScale * weight / total))
			sum += table[phase][tap]
		}
		table[phase][1] += coefficientScale - sum
	}
	return table
}

func fittedEdge(sine, cosine, halfFOV, centerLimit float64) float64 {
	lower, upper := 0.0, centerLimit
	for range 10 {
		tangent := (lower + upper) / 2
		distance := math.Hypot(sine, tangent)
		angle := tangent * math.Atan2(distance, cosine) / distance
		if angle < halfFOV {
			lower = tangent
		} else {
			upper = tangent
		}
	}
	return lower * 0.997
}

func makeMap(g geometry, p plane, c calibration) []samplePoint {
	const radians = math.Pi / 180
	fullHorizontal, fullVertical := c.InputHorizontal*radians, c.InputVertical*radians
	halfOutput := c.OutputHorizontal * radians / 2
	vertical := math.Tan(c.OutputVertical * radians / 2)
	centerLimit := math.Tan(fullVertical / 2)
	mapping := make([]samplePoint, p.width*p.height)
	for x := 0; x < p.width; x++ {
		u := (float64(x)*p.step + p.xPhase + 0.5) / float64(g.width)
		sine, cosine := math.Sincos((2*u - 1) * halfOutput)
		edge := vertical
		if c.FitVerticalEdges {
			edge = fittedEdge(sine, cosine, fullVertical/2, centerLimit)
		}
		middle := min(vertical, edge*1.25)
		for y := 0; y < p.height; y++ {
			v := (float64(y)*p.step + p.yPhase + 0.5) / float64(g.height)
			row := 2*v - 1
			amount := math.Abs(row)
			verticalScale := middle + (edge-middle)*(amount*amount*amount)
			offsetY := row * verticalScale
			distance := math.Hypot(sine, offsetY)
			incidence := math.Atan2(distance, cosine) / max(distance, 1e-12)
			sensorX, sensorY := sine*incidence/fullHorizontal, offsetY*incidence/fullVertical
			index := y*p.width + x
			if math.Abs(sensorX) >= 0.5 || math.Abs(sensorY) >= 0.5 {
				mapping[index].x = -32768
				continue
			}
			fromX := ((sensorX+0.5)*float64(g.width-1) - p.xPhase) / p.step
			fromY := ((sensorY+0.5)*float64(g.height-1) - p.yPhase) / p.step
			floorX, floorY := math.Floor(fromX), math.Floor(fromY)
			mapping[index] = samplePoint{x: int16(floorX), y: int16(floorY),
				xPhase: uint16(math.Round((fromX - floorX) * phases)), yPhase: uint16(math.Round((fromY - floorY) * phases))}
		}
	}
	return mapping
}

func resample(dst, src []byte, mapping []samplePoint, p plane) {
	const squared = coefficientScale * coefficientScale
	for pixel, point := range mapping {
		if point.x == -32768 {
			dst[pixel] = p.black
			continue
		}
		x, y := int(point.x), int(point.y)
		x0, x1 := max(0, x-1), max(0, x)
		x2, x3 := min(p.width-1, x+1), min(p.width-1, x+2)
		xw, yw := lanczosWeights[point.xPhase], lanczosWeights[point.yPhase]
		var value int
		for tap, weight := range yw {
			base := min(p.height-1, max(0, y+tap-1)) * p.width
			row := int(src[base+x0])*int(xw[0]) + int(src[base+x1])*int(xw[1]) +
				int(src[base+x2])*int(xw[2]) + int(src[base+x3])*int(xw[3])
			value += row * int(weight)
		}
		dst[pixel] = byte(min(255, max(0, (value+squared/2)/squared)))
	}
}
