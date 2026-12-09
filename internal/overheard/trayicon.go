package overheard

// recordingIconPixmaps is the red dot shown in the GNOME top bar while a
// session is recording. The StatusNotifierItem spec wants ARGB32 data in
// network byte order, which the AppIndicator extension converts to RGBA.
var recordingIconPixmaps = buildRecordingPixmaps([]int{16, 22, 24, 32, 44, 48})

func buildRecordingPixmaps(sizes []int) []iconPixmap {
	out := make([]iconPixmap, 0, len(sizes))
	for _, size := range sizes {
		out = append(out, iconPixmap{
			Width:  int32(size),
			Height: int32(size),
			Data:   redDotARGB(size),
		})
	}
	return out
}

// redDotARGB draws an anti-aliased red circle on a transparent background.
func redDotARGB(size int) []byte {
	const (
		samples   = 4
		red       = 0xE0
		green     = 0x1B
		blue      = 0x24
		radiusPct = 0.40
	)
	data := make([]byte, size*size*4)
	cx := float64(size) / 2
	cy := float64(size) / 2
	radius := float64(size) * radiusPct
	radius2 := radius * radius

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			inside := 0
			for sy := 0; sy < samples; sy++ {
				for sx := 0; sx < samples; sx++ {
					px := float64(x) + (float64(sx)+0.5)/samples
					py := float64(y) + (float64(sy)+0.5)/samples
					dx := px - cx
					dy := py - cy
					if dx*dx+dy*dy <= radius2 {
						inside++
					}
				}
			}
			alpha := byte(inside * 255 / (samples * samples))
			i := (y*size + x) * 4
			data[i] = alpha
			data[i+1] = red
			data[i+2] = green
			data[i+3] = blue
		}
	}
	return data
}
