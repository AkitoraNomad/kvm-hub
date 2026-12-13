//go:build linux && (amd64 || arm64)

package capture

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Modes returns discrete UVC sizes and integer frame rates. Devices with
// continuous/stepwise ranges can still be configured through the CLI.
type Mode struct {
	Size  string
	Rates []string
}

func Modes(path, format string) []Mode {
	if len(format) != 4 {
		return nil
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	defer unix.Close(fd)
	pixel := uint32(format[0]) | uint32(format[1])<<8 | uint32(format[2])<<16 | uint32(format[3])<<24
	var modes []Mode
	for i := uint32(0); i < 256; i++ {
		size := [11]uint32{i, pixel}
		if ioctl(fd, 0xc02c564a, &size) != nil || size[2] != 1 {
			break
		}
		m := Mode{Size: fmt.Sprintf("%dx%d", size[3], size[4])}
		for j := uint32(0); j < 64; j++ {
			interval := [13]uint32{j, pixel, size[3], size[4]}
			if ioctl(fd, 0xc034564b, &interval) != nil || interval[4] != 1 || interval[5] == 0 {
				break
			}
			rate := int(float64(interval[6])/float64(interval[5]) + .5)
			if rate > 0 {
				m.Rates = append(m.Rates, fmt.Sprint(rate))
			}
		}
		modes = append(modes, m)
	}
	return modes
}
