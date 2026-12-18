package transport

import (
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtp"
)

const playoutDelayURI = "http://www.webrtc.org/experiments/rtp-hdrext/playout-delay"

// playoutDelayFactory injects the WebRTC playout-delay RTP header extension
// (min=0ms, max=0ms) so Chrome/libwebrtc switches to zero-buffering low-latency
// rendering, and micro-paces oversized IDR bursts (>12 packets) to prevent
// Wi-Fi UDP TX ring drops and packet reordering.
type playoutDelayFactory struct{}

func (f *playoutDelayFactory) NewInterceptor(_ string) (interceptor.Interceptor, error) {
	return &playoutDelayInterceptor{}, nil
}

type playoutDelayInterceptor struct {
	interceptor.NoOp
}

func (p *playoutDelayInterceptor) BindLocalStream(info *interceptor.StreamInfo, writer interceptor.RTPWriter) interceptor.RTPWriter {
	var extID uint8
	for _, ext := range info.RTPHeaderExtensions {
		if ext.URI == playoutDelayURI && ext.ID > 0 && ext.ID <= 14 {
			extID = uint8(ext.ID)
			break
		}
	}

	var mu sync.Mutex
	var lastTS uint32
	var tsPkts int
	zeroPlayout := []byte{0x00, 0x00, 0x00} // min_delay=0 (0ms), max_delay=0 (0ms)

	return interceptor.RTPWriterFunc(func(header *rtp.Header, payload []byte, attributes interceptor.Attributes) (int, error) {
		if extID != 0 {
			_ = header.SetExtension(extID, zeroPlayout)
		}
		// Micro-pace only large IDR bursts (>12 packets of the same frame) so Wi-Fi
		// TX queues never drop or reorder packets. Normal P-frames have 0us delay.
		mu.Lock()
		if header.Timestamp == lastTS {
			tsPkts++
		} else {
			lastTS = header.Timestamp
			tsPkts = 1
		}
		shouldPace := tsPkts > 12 && (tsPkts%8 == 0)
		mu.Unlock()
		if shouldPace {
			time.Sleep(150 * time.Microsecond)
		}
		return writer.Write(header, payload, attributes)
	})
}
