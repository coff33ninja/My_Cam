package receiver

import "sync"

// FrameStore keeps the latest decoded frame and fans it out to subscribers.
// Subscribers use a single-slot channel so slow consumers always get the
// newest frame and memory stays bounded.
type FrameStore struct {
	mu      sync.RWMutex
	latest  []byte
	subs    map[uint64]chan []byte
	nextID  uint64
	frames  int64
}

func NewFrameStore() *FrameStore {
	return &FrameStore{subs: make(map[uint64]chan []byte)}
}

// Put stores a new frame and notifies all subscribers.
func (f *FrameStore) Put(frame []byte) {
	f.mu.Lock()
	f.latest = frame
	f.frames++
	for _, ch := range f.subs {
		select {
		case ch <- frame:
		default:
			// drop the stale frame so the newest always fits
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- frame:
			default:
			}
		}
	}
	f.mu.Unlock()
}

// Latest returns the most recently stored frame, or nil if none yet.
func (f *FrameStore) Latest() []byte {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.latest
}

// Frames returns the total number of frames stored.
func (f *FrameStore) Frames() int64 {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.frames
}

// Subscribe registers a subscriber for new frames. The channel carries one
// frame at a time and is closed on Unsubscribe.
func (f *FrameStore) Subscribe() (uint64, <-chan []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	ch := make(chan []byte, 1)
	f.subs[f.nextID] = ch
	return f.nextID, ch
}

func (f *FrameStore) Unsubscribe(id uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if ch, ok := f.subs[id]; ok {
		delete(f.subs, id)
		close(ch)
	}
}
