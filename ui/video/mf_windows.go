//go:build windows && (amd64 || arm64 || loong64)

package video

import (
	"errors"
	"fmt"
	"log"
	"math"
	"net/netip"
	"net/url"
	"path"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/egoist/mygo/internal/gpu/d3d11/device"
	"github.com/egoist/mygo/internal/media"
	"github.com/egoist/mygo/internal/scene"
	"github.com/egoist/mygo/ui"
)

// On Windows, Media Foundation plays the video: an IMFMediaEngine in
// frame-server mode, which decodes on a Direct3D 11 video device the
// engines share (in hardware, through DXVA, where the GPU has it), plays
// the sound and keeps the clock. As each frame of the window builds, the
// engine converts the picture due into a texture in BGRA of a ring of
// three (TransferVideoFrame, a copy on the GPU), each shared with the
// window's device by an NT handle and ordered by a keyed mutex (key 0),
// which the renderer opens once and reads where it is.

const ringSize = 3

// mp4Start is where the engine has Media Foundation begin an MP4, in
// place of 0. Played from 0 (as it opens, sought to 0, or looping by
// itself), Media Foundation plays the AAC encoder delay that an MP4's edit
// list cuts off: its clock stands, or starts again, while the picture runs
// on, which then stands, 0.2 s to 0.5 s in, for 0.1 s to 0.5 s, until the
// clock catches up, as the sound plays on. Begun at, or sought to, any
// time past 0, it cuts the delay off. Other containers begin at 0: Media
// Foundation lands a seek in an MPEG-TS elsewhere than asked, though not
// one to 0.
const mp4Start = time.Millisecond

// startOf is where the engine begins s: mp4Start where Media Foundation
// reads it as an MP4, which it tells by the extension of its name (or of
// the name setData gives it), else 0.
func startOf(s source) time.Duration {
	if s.data != nil {
		if len(s.data) >= 8 && string(s.data[4:8]) == "ftyp" {
			return mp4Start
		}
		return 0
	}
	name := s.path
	if name == "" {
		if u, err := url.Parse(s.url); err == nil {
			name = u.Path
		}
	}
	switch strings.ToLower(path.Ext(strings.ReplaceAll(name, `\`, "/"))) {
	case ".mp4", ".m4v", ".mov", ".3gp", ".3g2":
		return mp4Start
	}
	return 0
}

var (
	mfOnce sync.Once
	mfErr  error

	mfplat   = syscall.NewLazyDLL(device.SystemDir() + `\mfplat.dll`)
	ole32    = syscall.NewLazyDLL(device.SystemDir() + `\ole32.dll`)
	oleaut32 = syscall.NewLazyDLL(device.SystemDir() + `\oleaut32.dll`)
	shlwapi  = syscall.NewLazyDLL(device.SystemDir() + `\shlwapi.dll`)
	mf       = syscall.NewLazyDLL(device.SystemDir() + `\mf.dll`)
	propsys  = syscall.NewLazyDLL(device.SystemDir() + `\propsys.dll`)

	procMFStartup                    = mfplat.NewProc("MFStartup")
	procMFCreateDXGIDeviceManager    = mfplat.NewProc("MFCreateDXGIDeviceManager")
	procMFCreateAttributes           = mfplat.NewProc("MFCreateAttributes")
	procMFCreateMFByteStreamOnStream = mfplat.NewProc("MFCreateMFByteStreamOnStream")
	procCoInitializeEx               = ole32.NewProc("CoInitializeEx")
	procCoCreateInstance             = ole32.NewProc("CoCreateInstance")
	procCoTaskMemAlloc               = ole32.NewProc("CoTaskMemAlloc")
	procCoTaskMemFree                = ole32.NewProc("CoTaskMemFree")
	procSysAllocString               = oleaut32.NewProc("SysAllocString")
	procSysFreeString                = oleaut32.NewProc("SysFreeString")
	procSHCreateMemStream            = shlwapi.NewProc("SHCreateMemStream")
	procMFCreateProxyLocator         = mf.NewProc("MFCreateProxyLocator")
	procPSCreateMemoryPropertyStore  = propsys.NewProc("PSCreateMemoryPropertyStore")

	// notifyVtbl is the vtable of the engines' IMFMediaEngineNotify
	// objects, and engines the engines by the number each object holds.
	notifyVtbl [4]uintptr
	engines    sync.Map // uint64 → *mfEngine
	lastEngine atomic.Uint64
	lastShared atomic.Uint64

	// directProxy is an IMFNetProxyLocatorFactory whose proxy locators
	// use no proxy, CoTaskMemAlloc'd once, with its vtable; 0 where
	// Media Foundation lacks what it needs.
	directProxy     uintptr
	directProxyVtbl [4]uintptr
)

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	clsidMFMediaEngineClassFactory = guid{0xb44392da, 0x499b, 0x446b, [8]byte{0xa4, 0xcb, 0x00, 0x5f, 0xea, 0xd0, 0xe6, 0xd5}}
	iidIMFMediaEngineClassFactory  = guid{0x4d645ace, 0x26aa, 0x4688, [8]byte{0x9b, 0xe1, 0xdf, 0x35, 0x16, 0x99, 0x0b, 0x93}}
	iidIMFMediaEngineNotify        = guid{0xfee7c112, 0xe776, 0x42b5, [8]byte{0x9b, 0xbf, 0x00, 0x48, 0x52, 0x4e, 0x2b, 0xd5}}
	iidIMFMediaEngineEx            = guid{0x83015ead, 0xb1e6, 0x40d0, [8]byte{0xa9, 0x8a, 0x37, 0x14, 0x5f, 0xfe, 0x1a, 0xd1}}
	iidIUnknown                    = guid{0, 0, 0, [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidID3D10Multithread           = guid{0x9b7e4e00, 0x342c, 0x4106, [8]byte{0xa1, 0x9f, 0x4f, 0x27, 0x04, 0xf6, 0x89, 0xf0}}
	iidIDXGIKeyedMutex             = guid{0x9d8e1289, 0xd7b3, 0x465f, [8]byte{0x81, 0x26, 0x25, 0x0e, 0x34, 0x9a, 0xf8, 0x5d}}
	iidIDXGIDevice3                = guid{0x6007896c, 0x3244, 0x4afd, [8]byte{0xbf, 0x18, 0xa6, 0xd3, 0xbe, 0xda, 0x50, 0x23}}
	iidIDXGIResource1              = guid{0x30961379, 0x4609, 0x4a41, [8]byte{0x99, 0x8e, 0x54, 0xfe, 0x56, 0x7e, 0xe0, 0xc1}}
	mfMediaEngineCallback          = guid{0xc60381b8, 0x83a4, 0x41f8, [8]byte{0xa3, 0xd0, 0xde, 0x05, 0x07, 0x68, 0x49, 0xa9}}
	mfMediaEngineDXGIManager       = guid{0x065702da, 0x1094, 0x486d, [8]byte{0x86, 0x17, 0xee, 0x7c, 0xc4, 0xee, 0x46, 0x48}}
	mfMediaEngineVideoOutputFormat = guid{0x5066893c, 0x8cf9, 0x42bc, [8]byte{0x8b, 0x8a, 0x47, 0x22, 0x12, 0xe5, 0x27, 0x26}}

	mfMediaEngineSourceResolverConfigStore = guid{0x0ac0c497, 0xb3c4, 0x48c9, [8]byte{0x9c, 0xde, 0xbb, 0x8c, 0xa2, 0x44, 0x2c, 0xa3}}
	iidIMFNetProxyLocatorFactory           = guid{0xe9cd0384, 0xa268, 0x4bb4, [8]byte{0x82, 0xde, 0x65, 0x8d, 0x53, 0x57, 0x4d, 0x41}}
	iidIPropertyStore                      = guid{0x886d8eeb, 0x8cf2, 0x4446, [8]byte{0x8d, 0x02, 0xcd, 0xba, 0x1d, 0xbd, 0xcf, 0x99}}
	// Keys of the property stores of the source resolver and of proxy
	// locators (PID 0).
	mfNetSourceProxyLocatorFactory  = propertyKey{guid{0x3cb1f283, 0x0505, 0x4c5d, [8]byte{0xae, 0x71, 0x0a, 0x55, 0x63, 0x44, 0xef, 0xa1}}, 0}
	mfNetSourceProxyBypassForLocal  = propertyKey{guid{0x3cb1f286, 0x0505, 0x4c5d, [8]byte{0xae, 0x71, 0x0a, 0x55, 0x63, 0x44, 0xef, 0xa1}}, 0}
	mfNetSourceProxySettings        = propertyKey{guid{0x3cb1f287, 0x0505, 0x4c5d, [8]byte{0xae, 0x71, 0x0a, 0x55, 0x63, 0x44, 0xef, 0xa1}}, 0}
	mfNetSourceProxyRerunAutoDetect = propertyKey{guid{0x3cb1f289, 0x0505, 0x4c5d, [8]byte{0xae, 0x71, 0x0a, 0x55, 0x63, 0x44, 0xef, 0xa1}}, 0}
)

// propertyKey is PROPERTYKEY.
type propertyKey struct {
	fmtid guid
	pid   uint32
}

// propVariant is PROPVARIANT on 64-bit Windows: its type, and the
// first word of its 16-byte union.
type propVariant struct {
	vt  uint16
	_   [3]uint16
	val uintptr
	_   uintptr
}

const (
	vtI4      = 3
	vtUnknown = 13

	mfNetProxySettingNone = 0 // MFNET_PROXYSETTING_NONE
)

// The methods of the interfaces, by their places in the vtables.
const (
	comQueryInterface = 0
	comRelease        = 2

	attrSetUINT32  = 21
	attrSetUnknown = 27

	managerResetDevice = 7

	factoryCreateInstance = 3

	storeSetValue = 6

	engineGetError            = 3
	engineSetSource           = 6
	engineGetNetworkState     = 8
	engineGetReadyState       = 14
	engineIsSeeking           = 15
	engineGetCurrentTime      = 16
	engineSetCurrentTime      = 17
	engineGetDuration         = 19
	engineIsPaused            = 20
	engineSetDefaultRate      = 22
	engineSetPlaybackRate     = 24
	engineGetSeekable         = 26
	engineIsEnded             = 27
	enginePlay                = 32
	enginePause               = 33
	engineSetMuted            = 35
	engineSetVolume           = 37
	engineHasVideo            = 38
	engineHasAudio            = 39
	engineGetNativeVideoSize  = 40
	engineShutdown            = 42
	engineTransferVideoFrame  = 43
	engineOnVideoStreamTick   = 44
	engineExSetSourceFromByte = 45
	engineExFrameStep         = 51
	engineExSourceFlags       = 52

	timeRangeGetLength = 3
	timeRangeGetStart  = 4
	timeRangeGetEnd    = 5

	errorGetErrorCode    = 3
	errorGetExtendedCode = 4

	multithreadSetProtected = 5

	dxgiDeviceTrim = 17 // IDXGIDevice3

	devCreateTexture2D        = 5
	devGetDeviceRemovedReason = 39
	devGetImmediateContext    = 40
	ctxMap                    = 14
	ctxUnmap                  = 15
	ctxCopyResource           = 47
	ctxClearState             = 110
	ctxFlush                  = 111

	keyedAcquireSync = 8
	keyedReleaseSync = 9

	resourceCreateSharedHandle = 13
)

// Media engine events (MF_MEDIA_ENGINE_EVENT).
const (
	eventError          = 5
	eventLoadedMetadata = 10
	eventLoadedData     = 11
	eventWaiting        = 12
	eventPlaying        = 13
	eventCanPlay        = 14
	eventSeeked         = 17
	eventEnded          = 19
	eventDurationChange = 21

	eventFrameStepCompleted = 1007
)

type texture2DDesc struct {
	Width, Height, MipLevels, ArraySize, Format, SampleCount, SampleQuality, Usage, BindFlags, CPUAccessFlags, MiscFlags uint32
}

func failed(hr uintptr) bool { return int32(uint32(hr)) < 0 }

// cptr is the pointer of an address of native memory.
func cptr(a uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&a)) }

// call calls method i of a COM object, returning its HRESULT, and what
// the call left in the first floating point register on amd64. Pointers
// converted to uintptr in the call stay valid until it returns
// (go:uintptrescapes).
//
//go:uintptrescapes
func call(obj uintptr, i int, args ...uintptr) uintptr {
	r, _ := callRaw(obj, i, args...)
	return r
}

func callRaw(obj uintptr, i int, args ...uintptr) (uintptr, uintptr) {
	fn := method(obj, i)
	a := make([]uintptr, 0, len(args)+1)
	a = append(a, obj)
	a = append(a, args...)
	r1, r2, _ := syscall.SyscallN(fn, a...)
	return r1, r2
}

func method(obj uintptr, i int) uintptr {
	vtbl := *(*uintptr)(cptr(obj))
	return *(*uintptr)(cptr(vtbl + uintptr(i)*unsafe.Sizeof(uintptr(0))))
}

func free(p *uintptr) {
	if *p != 0 {
		call(*p, comRelease)
		*p = 0
	}
}

func loadMediaFoundation() error {
	mfOnce.Do(func() {
		for _, p := range []*syscall.LazyProc{procMFStartup, procMFCreateDXGIDeviceManager, procMFCreateAttributes, procMFCreateMFByteStreamOnStream, procCoCreateInstance, procSysAllocString, procSHCreateMemStream} {
			if err := p.Find(); err != nil {
				// Windows Server without its Media Foundation feature, or
				// an N edition without the Media Feature Pack.
				mfErr = fmt.Errorf("%w: %v", ErrUnsupported, err)
				return
			}
		}
		const mfVersion, mfStartupFull = 0x00020070, 0
		if hr, _, _ := procMFStartup.Call(mfVersion, mfStartupFull); failed(hr) {
			mfErr = fmt.Errorf("%w: MFStartup: %#x", ErrUnsupported, uint32(hr))
			return
		}
		if err := loadFloatCalls(); err != nil {
			mfErr = err
			return
		}
		notifyVtbl = [4]uintptr{
			syscall.NewCallback(notifyQueryInterface),
			syscall.NewCallback(notifyAddRef),
			syscall.NewCallback(notifyRelease),
			syscall.NewCallback(notifyEvent),
		}
		if procMFCreateProxyLocator.Find() == nil && procPSCreateMemoryPropertyStore.Find() == nil {
			staticRef := syscall.NewCallback(staticAddRef)
			directProxyVtbl = [4]uintptr{
				syscall.NewCallback(directProxyQueryInterface),
				staticRef,
				staticRef,
				syscall.NewCallback(directProxyLocator),
			}
			if p, _, _ := procCoTaskMemAlloc.Call(unsafe.Sizeof(uintptr(0))); p != 0 {
				*(*uintptr)(cptr(p)) = uintptr(unsafe.Pointer(&directProxyVtbl))
				directProxy = p
			}
		}
	})
	return mfErr
}

// isLoopback reports whether rawURL names a server on this computer.
func isLoopback(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := u.Hostname()
	if strings.EqualFold(h, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.IsLoopback()
}

type propEntry struct {
	key propertyKey
	val propVariant
}

// directResolverStore returns a property store for the source resolver
// whose proxy settings and proxy locators use no proxy, or 0. Media
// Foundation otherwise takes the browser's proxy for HTTP, and a proxy
// that does not reach a server on this computer fails the source (#258).
func directResolverStore() uintptr {
	if directProxy == 0 {
		return 0
	}
	return newPropertyStore(
		propEntry{mfNetSourceProxyLocatorFactory, propVariant{vt: vtUnknown, val: directProxy}},
		propEntry{mfNetSourceProxySettings, propVariant{vt: vtI4, val: mfNetProxySettingNone}},
		propEntry{mfNetSourceProxyRerunAutoDetect, propVariant{vt: vtI4, val: 1}},
		propEntry{mfNetSourceProxyBypassForLocal, propVariant{vt: vtI4, val: 1}},
	)
}

// newPropertyStore returns a property store in memory holding entries, or 0.
func newPropertyStore(entries ...propEntry) uintptr {
	var store uintptr
	if hr, _, _ := procPSCreateMemoryPropertyStore.Call(uintptr(unsafe.Pointer(&iidIPropertyStore)), uintptr(unsafe.Pointer(&store))); failed(hr) {
		return 0
	}
	for i := range entries {
		if failed(call(store, storeSetValue, uintptr(unsafe.Pointer(&entries[i].key)), uintptr(unsafe.Pointer(&entries[i].val)))) {
			free(&store)
			return 0
		}
	}
	return store
}

func directProxyQueryInterface(this, riid, out uintptr) uintptr {
	g := *(*guid)(cptr(riid))
	if g == iidIUnknown || g == iidIMFNetProxyLocatorFactory {
		*(*uintptr)(cptr(out)) = this
		staticAddRef(this)
		return 0
	}
	*(*uintptr)(cptr(out)) = 0
	return 0x80004002 // E_NOINTERFACE
}

// directProxyLocator is IMFNetProxyLocatorFactory.CreateProxyLocator,
// called by Media Foundation on threads of its own.
func directProxyLocator(this, protocol, out uintptr) uintptr {
	directProxyCalls.Add(1)
	config := newPropertyStore(
		propEntry{mfNetSourceProxySettings, propVariant{vt: vtI4, val: mfNetProxySettingNone}},
		propEntry{mfNetSourceProxyRerunAutoDetect, propVariant{vt: vtI4, val: 1}},
		propEntry{mfNetSourceProxyBypassForLocal, propVariant{vt: vtI4, val: 1}},
	)
	if config == 0 {
		return 0x80004005 // E_FAIL
	}
	defer free(&config)
	hr, _, _ := procMFCreateProxyLocator.Call(protocol, config, out)
	return hr
}

type notifyObject struct {
	vtbl uintptr
	id   uint64
	refs atomic.Int32
}

func newNotify(id uint64) (uintptr, error) {
	n, _, _ := procCoTaskMemAlloc.Call(unsafe.Sizeof(notifyObject{}))
	if n == 0 {
		return 0, errors.New("video: out of memory")
	}
	obj := (*notifyObject)(cptr(n))
	*obj = notifyObject{vtbl: uintptr(unsafe.Pointer(&notifyVtbl)), id: id}
	obj.refs.Store(1)
	return n, nil
}

func staticAddRef(this uintptr) uintptr { return 1 }

func notifyQueryInterface(this, riid, out uintptr) uintptr {
	g := *(*guid)(cptr(riid))
	if g == iidIUnknown || g == iidIMFMediaEngineNotify {
		*(*uintptr)(cptr(out)) = this
		notifyAddRef(this)
		return 0
	}
	*(*uintptr)(cptr(out)) = 0
	return 0x80004002 // E_NOINTERFACE
}

func notifyAddRef(this uintptr) uintptr {
	return uintptr((*notifyObject)(cptr(this)).refs.Add(1))
}

func notifyRelease(this uintptr) uintptr {
	n := (*notifyObject)(cptr(this)).refs.Add(-1)
	if n == 0 {
		procCoTaskMemFree.Call(this)
	}
	return uintptr(n)
}

func notifyEvent(this, event, param1, param2 uintptr) uintptr {
	id := (*notifyObject)(cptr(this)).id
	if v, ok := engines.Load(id); ok {
		v.(*mfEngine).event(uint32(event), param1, uint32(param2))
	}
	return 0
}

type videoDevice struct {
	ctxMu             sync.Mutex
	dev, ctx, manager uintptr
	mt                uintptr
	// refs counts the engines holding the device, the pool, and a trim due,
	// which trimDue tells of. videoPool guards both.
	refs    int
	trimDue bool
}

var videoPool struct {
	sync.Mutex
	cur *videoDevice
}

var videoDeviceRemoved = func(dev uintptr) bool {
	return call(dev, devGetDeviceRemovedReason) != 0
}

func acquireVideoDevice() (*videoDevice, error) {
	videoPool.Lock()
	defer videoPool.Unlock()
	d := videoPool.cur
	if d != nil && videoDeviceRemoved(d.dev) {
		videoPool.cur = nil
		d.refs--
		stale := d
		d = nil
		if stale.refs == 0 {
			defer stale.freeNative()
		}
	}
	if d == nil {
		dev, ctx, _, err := device.NewForVideo()
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
		}
		d = &videoDevice{dev: dev, ctx: ctx, refs: 1}
		if !failed(call(dev, comQueryInterface, uintptr(unsafe.Pointer(&iidID3D10Multithread)), uintptr(unsafe.Pointer(&d.mt)))) {
			call(d.mt, multithreadSetProtected, 1)
		}
		var token uint32
		if hr, _, _ := procMFCreateDXGIDeviceManager.Call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&d.manager))); failed(hr) {
			d.freeNative()
			return nil, fmt.Errorf("video: MFCreateDXGIDeviceManager: %#x", uint32(hr))
		}
		if hr := call(d.manager, managerResetDevice, dev, uintptr(token)); failed(hr) {
			d.freeNative()
			return nil, fmt.Errorf("video: IMFDXGIDeviceManager.ResetDevice: %#x", uint32(hr))
		}
		videoPool.cur = d
	}
	d.refs++
	return d, nil
}

func (d *videoDevice) put() {
	videoPool.Lock()
	d.refs--
	zero := d.refs == 0
	videoPool.Unlock()
	if zero {
		d.freeNative()
	}
}

func (d *videoDevice) flush() {
	d.ctxMu.Lock()
	if d.ctx != 0 {
		call(d.ctx, ctxFlush)
	}
	d.ctxMu.Unlock()
}

// trimDelay is how long after an engine closes its device is trimmed: long
// enough for Media Foundation to let go of the engine's decoder, on threads
// of its own, and for videos closed together to share a trim, and short
// enough that the video opened in its place shows no picture yet. A trim
// takes 10 to 20 ms, and a second later cost that video a frame or two.
const trimDelay = 100 * time.Millisecond

// trimVideoDevice has the driver give back the memory it keeps for a device
// to use again (IDXGIDevice3::Trim); tests replace it.
var trimVideoDevice = func(dev uintptr) {
	var d uintptr
	if failed(call(dev, comQueryInterface, uintptr(unsafe.Pointer(&iidIDXGIDevice3)), uintptr(unsafe.Pointer(&d)))) {
		return // before Windows 8.1
	}
	call(d, dxgiDeviceTrim)
	free(&d)
}

// trimLater trims the device in trimDelay, unless a trim is due already. The
// device outlives its engines (videoPool), and with it the buffers the driver
// made for their decoders: some 70 MB of the process's memory for each 4K
// video on an NVIDIA GPU, which it kept with every video closed.
func (d *videoDevice) trimLater() {
	videoPool.Lock()
	defer videoPool.Unlock()
	if d.trimDue {
		return
	}
	d.trimDue = true
	d.refs++
	time.AfterFunc(trimDelay, func() {
		videoPool.Lock()
		d.trimDue = false
		videoPool.Unlock()
		d.ctxMu.Lock()
		trimVideoDevice(d.dev)
		d.ctxMu.Unlock()
		d.put()
	})
}

func (d *videoDevice) freeNative() {
	d.ctxMu.Lock()
	if d.ctx != 0 {
		call(d.ctx, ctxClearState)
		call(d.ctx, ctxFlush)
	}
	free(&d.manager)
	free(&d.mt)
	free(&d.ctx)
	free(&d.dev)
	d.ctxMu.Unlock()
}

// mfEngine plays a video with an IMFMediaEngine.
type mfEngine struct {
	id                 uint64
	engine, ex         uintptr // IMFMediaEngine, IMFMediaEngineEx
	notify             uintptr // the IMFMediaEngineNotify, CoTaskMemAlloc'd
	vdev               *videoDevice
	staging            uintptr // for reading a picture back (RGBA)
	stagingW, stagingH int

	// ring are the shared textures the engine converts pictures into:
	// shown the one Frame last returned, -1 for none.
	ring  [ringSize]sharedFrame
	shown int
	w, h  int
	// pictured tells a new picture came since the last seek; reseek
	// that Frame seeks again, to what Seek asked for, once the step it
	// took is done, and resought how often it did since Seek.
	pictured, reseek bool
	resought         int

	mu        sync.Mutex
	wake      func()
	state     media.State
	err       error
	loop      bool
	seekTo    time.Duration
	seekSince time.Time // a seek not landed yet, until eventSeeked
	// landed tells a seek landed (eventSeeked) with no picture since
	// it, for Frame to step to the picture there if the engine has none.
	landed bool
	// stepped tells a frame step completed since Frame took one.
	stepped bool
	// loaded tells the engine has the data of the first picture
	// (eventLoadedData), and polling that a wake for the window to look
	// for it again is due (pollFirst).
	loaded, polling bool
	closed          bool
	// start is where the video begins (startOf), in place of 0.
	start time.Duration
	// life is held by loopBack and tickUnseen as they call the engine, and
	// by Close as it frees it.
	life sync.RWMutex

	// pulled is when Frame last asked the engine for a picture (UnixNano),
	// and tickMu orders its asking with tickUnseen's. playing tells Play
	// came after any Pause, unseen that tickUnseen runs, rate the last
	// playback rate set, and onDormant an optional callback when the engine
	// enters unseen power-saving mode (all under mu). Lock order: life -> tickMu -> mu.
	pulled          atomic.Int64
	dormant         atomic.Bool
	unseenTicks     atomic.Uint64
	tickMu          sync.Mutex
	dormantPaused   bool
	playing, unseen bool
	rate            float64
	player          *ui.VideoPlayer
	onDormant       func()
}

// unseenTick is how often a playing video no window asks for pictures is
// ticked during unseenGrace (tickUnseen). Past unseenGrace, ticking stops
// so hardware video decoding goes idle until Frame is called again (#372).
const (
	unseenTick  = 100 * time.Millisecond
	unseenGrace = 2 * time.Second
)

// sharedFrame is a texture of the ring, and its surface.
type sharedFrame struct {
	tex, mutex uintptr
	surface    *scene.Surface
	w, h       int
}

func newEngine(s source) (media.Engine, error) {
	if err := loadMediaFoundation(); err != nil {
		return nil, err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// COM, for CoCreateInstance on this thread: the app's thread may
	// have it already, in its own mode, which serves.
	procCoInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED

	e := &mfEngine{id: lastEngine.Add(1), shown: -1, rate: 1}
	ok := false
	defer func() {
		if !ok {
			e.release()
		}
	}()
	var err error
	if e.vdev, err = acquireVideoDevice(); err != nil {
		return nil, err
	}
	if e.notify, err = newNotify(e.id); err != nil {
		return nil, err
	}
	engines.Store(e.id, e)

	var attrs, factory uintptr
	if hr, _, _ := procMFCreateAttributes.Call(uintptr(unsafe.Pointer(&attrs)), 4); failed(hr) {
		return nil, fmt.Errorf("video: MFCreateAttributes: %#x", uint32(hr))
	}
	defer free(&attrs)
	call(attrs, attrSetUnknown, uintptr(unsafe.Pointer(&mfMediaEngineCallback)), e.notify)
	call(attrs, attrSetUnknown, uintptr(unsafe.Pointer(&mfMediaEngineDXGIManager)), e.vdev.manager)
	const formatB8G8R8A8Unorm = 87
	call(attrs, attrSetUINT32, uintptr(unsafe.Pointer(&mfMediaEngineVideoOutputFormat)), formatB8G8R8A8Unorm)
	// A server on this computer, such as an app's own that relays the
	// video, is never reached through a proxy.
	if s.data == nil && s.path == "" && isLoopback(s.url) {
		if store := directResolverStore(); store != 0 {
			call(attrs, attrSetUnknown, uintptr(unsafe.Pointer(&mfMediaEngineSourceResolverConfigStore)), store)
			free(&store)
		}
	}
	const clsctxInprocServer = 1
	if hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMFMediaEngineClassFactory)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidIMFMediaEngineClassFactory)), uintptr(unsafe.Pointer(&factory))); failed(hr) {
		return nil, fmt.Errorf("%w: no media engine: %#x", ErrUnsupported, uint32(hr))
	}
	defer free(&factory)
	if hr := call(factory, factoryCreateInstance, 0, attrs, uintptr(unsafe.Pointer(&e.engine))); failed(hr) {
		return nil, fmt.Errorf("video: IMFMediaEngineClassFactory.CreateInstance: %#x", uint32(hr))
	}
	call(e.engine, comQueryInterface, uintptr(unsafe.Pointer(&iidIMFMediaEngineEx)), uintptr(unsafe.Pointer(&e.ex)))

	if s.data != nil {
		if err := e.setData(s.data); err != nil {
			return nil, err
		}
	} else if rs := openRangeStream(s.url); rs != nil {
		if err := e.setStream(rs, s.url); err != nil {
			return nil, err
		}
	} else {
		// Media Foundation reads the percent-escapes of a file: URL as
		// bytes of the system's code page, not UTF-8, so a file whose path
		// is not ASCII goes by its path, which SetSource takes as well.
		src := s.url
		if s.path != "" {
			src = s.path
		}
		url := bstr(src)
		hr := call(e.engine, engineSetSource, url)
		procSysFreeString.Call(url)
		if failed(hr) {
			return nil, fmt.Errorf("video: cannot open %s: %#x", s.url, uint32(hr))
		}
	}
	if e.start = startOf(s); e.start > 0 {
		// Set before the video loads, the time is where it begins.
		callSetDouble(e.engine, engineSetCurrentTime, e.start.Seconds())
	}
	ok = true
	return e, nil
}

// setData has the engine read the video from bytes in memory, through a
// stream in memory: no file.
func (e *mfEngine) setData(data []byte) error {
	if e.ex == 0 {
		return fmt.Errorf("%w: no IMFMediaEngineEx", ErrUnsupported)
	}
	stream, _, _ := procSHCreateMemStream.Call(uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	if stream == 0 {
		return errors.New("video: out of memory")
	}
	defer free(&stream)
	// The URL names only the type, for the engine to choose its source.
	name := "data.mp4"
	if len(data) >= 12 && string(data[4:8]) == "ftyp" && string(data[8:12]) == "qt  " {
		name = "data.mov"
	} else if len(data) >= 4 && string(data[:4]) == "\x1a\x45\xdf\xa3" {
		name = "data.webm"
	}
	return e.setIStream(stream, name)
}

// setStream has the engine read the video at url through s (rangeStream).
func (e *mfEngine) setStream(s *rangeStream, url string) error {
	if e.ex == 0 {
		s.close()
		return fmt.Errorf("%w: no IMFMediaEngineEx", ErrUnsupported)
	}
	stream, err := newStreamObject(s)
	if err != nil {
		s.close()
		return err
	}
	defer free(&stream)
	return e.setIStream(stream, url)
}

// setIStream has the engine read the video from an IStream, whose type
// the extension of name tells.
func (e *mfEngine) setIStream(stream uintptr, name string) error {
	var bs uintptr
	if hr, _, _ := procMFCreateMFByteStreamOnStream.Call(stream, uintptr(unsafe.Pointer(&bs))); failed(hr) {
		return fmt.Errorf("video: MFCreateMFByteStreamOnStream: %#x", uint32(hr))
	}
	defer free(&bs)
	url := bstr(name)
	defer procSysFreeString.Call(url)
	if hr := call(e.ex, engineExSetSourceFromByte, bs, url); failed(hr) {
		return fmt.Errorf("video: cannot open the video: %#x", uint32(hr))
	}
	return nil
}

func bstr(s string) uintptr {
	p, _ := syscall.UTF16PtrFromString(s)
	b, _, _ := procSysAllocString.Call(uintptr(unsafe.Pointer(p)))
	return b
}

// event takes an event of the engine, on a thread of Media Foundation's.
func (e *mfEngine) event(event uint32, param1 uintptr, param2 uint32) {
	e.mu.Lock()
	switch event {
	case eventError:
		e.state = media.Failed
		e.err = fmt.Errorf("video: Media Foundation could not play the video (error %d, %#x)", param1, param2)
	case eventEnded:
		if e.loop {
			go e.loopBack()
		} else {
			e.state = media.Ended
		}
	case eventWaiting:
		if e.state == media.Ready {
			e.state = media.Buffering
		}
	case eventPlaying, eventCanPlay:
		if e.state == media.Buffering {
			e.state = media.Ready
		}
	case eventSeeked:
		// A seek of Seek's lands, not the engine's own to its start.
		e.landed = !e.seekSince.IsZero()
		e.seekSince = time.Time{}
	case eventFrameStepCompleted:
		e.stepped = true
	case eventLoadedData:
		e.loaded = true
	case eventLoadedMetadata, eventDurationChange:
	default:
		e.mu.Unlock()
		return
	}
	wake := e.wake
	e.mu.Unlock()
	if wake != nil {
		wake()
	}
}

func (e *mfEngine) SetWake(wake func()) {
	e.mu.Lock()
	e.wake = wake
	e.mu.Unlock()
}

func (e *mfEngine) bindPlayer(p *ui.VideoPlayer) {
	e.mu.Lock()
	e.player = p
	e.mu.Unlock()
}

func (e *mfEngine) unseenNow() bool {
	return e.dormant.Load()
}

func (e *mfEngine) setOnUnseen(fn func()) {
	e.mu.Lock()
	e.onDormant = fn
	e.mu.Unlock()
}

func (e *mfEngine) Frame(time.Time) (media.Picture, bool, bool) {
	changed := false
	var pts int64
	var startTick bool
	e.tickMu.Lock()
	e.pulled.Store(time.Now().UnixNano())
	woke := e.dormant.Swap(false)
	wasPaused := e.dormantPaused
	if wasPaused {
		e.dormantPaused = false
	}
	if woke {
		e.mu.Lock()
		playing := e.playing && !e.closed
		rate := e.rate
		if playing && !e.unseen {
			e.unseen = true
			startTick = true
		}
		e.mu.Unlock()
		if playing {
			if wasPaused {
				call(e.engine, enginePlay)
			} else {
				if rate <= 0 {
					rate = 1
				}
				// Nudging the playback rate resets Media Foundation's MFT
				// frame-drop mode after an unseen sleep without seeking or
				// interrupting audio (#372, #313).
				callSetDouble(e.engine, engineSetPlaybackRate, rate*1.001)
				callSetDouble(e.engine, engineSetPlaybackRate, rate)
			}
		}
	}
	fresh := call(e.engine, engineOnVideoStreamTick, uintptr(unsafe.Pointer(&pts))) == 0 // S_OK: a new picture
	e.tickMu.Unlock()
	if startTick {
		go e.tickUnseen()
	}
	e.mu.Lock()
	landed, to, stepped, since := e.landed, e.seekTo, e.stepped, e.seekSince
	e.mu.Unlock()
	if fresh && !since.IsZero() && call(e.engine, engineIsSeeking) == 0 {
		// A new picture with a seek not landed and the engine not
		// seeking: it landed and its event is on the way, or the engine
		// dropped it, which it does without a word where the source has
		// no time to seek to (#310).
		e.endSeek(since, "")
	}
	if landed && (fresh || call(e.engine, engineIsSeeking) == 0) {
		e.mu.Lock()
		e.landed = false
		e.mu.Unlock()
		if !fresh && !e.pictured && e.ex != 0 && call(e.engine, engineIsPaused) != 0 {
			// A seek of a paused video landed with no picture, which then
			// never comes (Media Foundation on Windows on Arm, about one
			// seek in three): a step forward shows the one there, and
			// keeps the position. A seek just after a pause, as the video
			// starts playing, may also land where the video was (about one
			// in ten), and seeking again at once lands there too: once the
			// step is done, Frame seeks again, up to three times, and
			// shows none of the pictures from where the video was.
			if at := callGetDouble(e.engine, engineGetCurrentTime); e.resought < 3 && math.Abs(at-to.Seconds()) > 0.001 {
				e.reseek = true
				e.resought++
			}
			e.mu.Lock()
			e.stepped, stepped = false, false
			e.mu.Unlock()
			call(e.ex, engineExFrameStep, 1)
		}
	}
	if e.reseek {
		if stepped {
			e.reseek = false
			e.seek(to)
		}
	} else if fresh {
		e.pictured = true
		var w, h uint32
		call(e.engine, engineGetNativeVideoSize, uintptr(unsafe.Pointer(&w)), uintptr(unsafe.Pointer(&h)))
		if w > 0 && h > 0 {
			i := (e.shown + 1) % ringSize
			if e.transfer(i, int(w), int(h)) {
				e.shown, changed = i, true
				e.w, e.h = int(w), int(h)
				e.mu.Lock()
				if e.state == media.Loading {
					e.state = media.Ready
				}
				e.mu.Unlock()
			}
		}
	}
	if e.shown < 0 {
		e.pollFirst()
		return media.Picture{}, false, false
	}
	f := &e.ring[e.shown]
	i := e.shown
	return media.Picture{Surface: f.surface, W: f.w, H: f.h, RGBA: func(dst []byte) []byte { return e.readBack(i, dst) }}, changed, true
}

// pollFirst wakes the window again soon while the first picture is
// loaded but not there yet. No event tells a picture came, and the last
// one may come before it does: where decoding is slow (Windows 11 on Arm
// in a VM without a GPU, even for H.264), Playing comes, the frame it
// wakes for finds no picture (OnVideoStreamTick is S_FALSE), and no
// event that wakes comes again until the end, so a window that builds
// frames only when woken shows nothing (#1830). Until the first picture,
// Frame asks for another look at the engine's interval, as Media
// Foundation's samples look at every vsync.
func (e *mfEngine) pollFirst() {
	e.mu.Lock()
	due := !e.polling && e.loaded && e.state == media.Loading && e.wake != nil
	e.mu.Unlock()
	// A video of sound alone has no picture to wait for.
	if !due || call(e.engine, engineHasVideo) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.polling {
		return
	}
	e.polling = true
	time.AfterFunc(e.Interval(), func() {
		e.mu.Lock()
		e.polling = false
		wake := e.wake
		e.mu.Unlock()
		if wake != nil {
			wake()
		}
	})
}

// transfer converts the picture due into texture i of the ring, which it
// makes, or makes again at another size, under its keyed mutex.
func (e *mfEngine) transfer(i, w, h int) bool {
	f := &e.ring[i]
	if f.tex == 0 || f.w != w || f.h != h {
		e.freeFrame(f)
		if !e.newShared(f, w, h) {
			return false
		}
	}
	const acquireTimeout = 100 // ms: the renderer reads the texture meanwhile
	if hr := call(f.mutex, keyedAcquireSync, 0, acquireTimeout); failed(hr) || hr == 0x102 {
		return false
	}
	rect := [4]int32{0, 0, int32(w), int32(h)}
	border := uint32(0xff000000) // opaque black, MFARGB
	hr := call(e.engine, engineTransferVideoFrame, f.tex, 0, uintptr(unsafe.Pointer(&rect)), uintptr(unsafe.Pointer(&border)))
	call(f.mutex, keyedReleaseSync, 0)
	return !failed(hr)
}

// newShared makes f a w×h texture in BGRA that the engine converts into
// and the window's device opens, by an NT handle, with a keyed mutex.
func (e *mfEngine) newShared(f *sharedFrame, w, h int) bool {
	const (
		formatB8G8R8A8Unorm  = 87
		usageDefault         = 0
		bindShaderResource   = 0x8
		bindRenderTarget     = 0x20
		miscSharedKeyedMutex = 0x100
		miscSharedNTHandle   = 0x800
		sharedRead           = 0x80000000
		sharedWrite          = 1
	)
	desc := texture2DDesc{Width: uint32(w), Height: uint32(h), MipLevels: 1, ArraySize: 1, Format: formatB8G8R8A8Unorm, SampleCount: 1,
		Usage: usageDefault, BindFlags: bindShaderResource | bindRenderTarget, MiscFlags: miscSharedKeyedMutex | miscSharedNTHandle}
	if failed(call(e.vdev.dev, devCreateTexture2D, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&f.tex)))) {
		f.tex = 0
		return false
	}
	var res, handle uintptr
	if failed(call(f.tex, comQueryInterface, uintptr(unsafe.Pointer(&iidIDXGIKeyedMutex)), uintptr(unsafe.Pointer(&f.mutex)))) ||
		failed(call(f.tex, comQueryInterface, uintptr(unsafe.Pointer(&iidIDXGIResource1)), uintptr(unsafe.Pointer(&res)))) {
		e.freeFrame(f)
		return false
	}
	hr := call(res, resourceCreateSharedHandle, 0, sharedRead|sharedWrite, 0, uintptr(unsafe.Pointer(&handle)))
	free(&res)
	if failed(hr) {
		e.freeFrame(f)
		return false
	}
	f.w, f.h = w, h
	f.surface = &scene.Surface{Format: scene.SurfaceBGRA, Native: handle, NativeID: lastShared.Add(1)}
	// The handle stays open while anything shows the surface: a renderer
	// opens it as it first draws it.
	runtime.AddCleanup(f.surface, func(h uintptr) { syscall.CloseHandle(syscall.Handle(h)) }, handle)
	return true
}

func (e *mfEngine) freeFrame(f *sharedFrame) {
	free(&f.mutex)
	free(&f.tex)
	f.surface = nil
}

// readBack copies texture i of the ring into premultiplied RGBA, for the
// CPU renderer, through a staging texture. Uses TryRLock on e.life so an
// asynchronous Close running engineShutdown on a worker goroutine never
// stalls the UI thread or races with e.release().
func (e *mfEngine) readBack(i int, dst []byte) []byte {
	e.mu.Lock()
	closed := e.closed
	e.mu.Unlock()
	if closed || !e.life.TryRLock() {
		return nil
	}
	defer e.life.RUnlock()
	e.mu.Lock()
	closed = e.closed
	e.mu.Unlock()
	f := &e.ring[i]
	if closed || f.tex == 0 || e.vdev == nil {
		return nil
	}
	e.vdev.ctxMu.Lock()
	defer e.vdev.ctxMu.Unlock()
	w, h := f.w, f.h
	if e.staging == 0 || e.stagingW != w || e.stagingH != h {
		free(&e.staging)
		const usageStaging, cpuAccessRead = 3, 0x20000
		desc := texture2DDesc{Width: uint32(w), Height: uint32(h), MipLevels: 1, ArraySize: 1, Format: 87, SampleCount: 1,
			Usage: usageStaging, CPUAccessFlags: cpuAccessRead}
		if failed(call(e.vdev.dev, devCreateTexture2D, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&e.staging)))) {
			e.staging = 0
			return nil
		}
		e.stagingW, e.stagingH = w, h
	}
	if hr := call(f.mutex, keyedAcquireSync, 0, 1000); failed(hr) || hr == 0x102 {
		return nil
	}
	call(e.vdev.ctx, ctxCopyResource, e.staging, f.tex)
	call(f.mutex, keyedReleaseSync, 0)
	var mapped struct {
		data               uintptr
		rowPitch, depthPit uint32
	}
	const mapRead = 1
	if failed(call(e.vdev.ctx, ctxMap, e.staging, 0, mapRead, 0, uintptr(unsafe.Pointer(&mapped)))) {
		return nil
	}
	defer call(e.vdev.ctx, ctxUnmap, e.staging, 0)
	n := 4 * w * h
	if cap(dst) < n {
		dst = make([]byte, n)
	}
	dst = dst[:n]
	src := unsafe.Slice((*byte)(cptr(mapped.data)), int(mapped.rowPitch)*h)
	for y := range h {
		row, out := src[y*int(mapped.rowPitch):][:4*w], dst[4*w*y:][:4*w]
		for x := 0; x < 4*w; x += 4 {
			out[x], out[x+1], out[x+2], out[x+3] = row[x+2], row[x+1], row[x], 255
		}
	}
	return dst
}

func (e *mfEngine) Interval() time.Duration { return time.Second / 60 }

func (e *mfEngine) State() (media.State, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state, e.err
}

func (e *mfEngine) Size() (int, int) { return e.w, e.h }

func (e *mfEngine) Duration() time.Duration {
	d := callGetDouble(e.engine, engineGetDuration)
	if math.IsNaN(d) || math.IsInf(d, 0) || d <= 0 {
		return 0
	}
	return time.Duration(d * float64(time.Second))
}

func (e *mfEngine) Position() time.Duration {
	e.mu.Lock()
	if !e.seekSince.IsZero() {
		d := e.seekTo
		e.mu.Unlock()
		return d
	}
	e.mu.Unlock()
	d := callGetDouble(e.engine, engineGetCurrentTime)
	if math.IsNaN(d) || d < 0 {
		return 0
	}
	return time.Duration(d * float64(time.Second))
}

func (e *mfEngine) Play() {
	e.tickMu.Lock()
	e.dormantPaused = false
	e.dormant.Store(false)
	e.pulled.Store(time.Now().UnixNano())
	e.mu.Lock()
	if e.state == media.Ended {
		e.state = media.Ready
	}
	start := !e.unseen
	e.playing, e.unseen = true, true
	e.mu.Unlock()
	e.tickMu.Unlock()
	call(e.engine, enginePlay)
	if start {
		go e.tickUnseen()
	}
}

// tickUnseen ticks the engine while it plays and no window asks it for
// pictures during unseenGrace: short switches stay warm, while minimizing
// or hiding to the tray past unseenGrace stops OnVideoStreamTick so DXVA
// hardware decoding drops to 0% (#372). Audio-only clocks keep playing in
// MF, and Frame resets MF's drop mode on return (#313); video-only streams
// pause until Frame returns.
func (e *mfEngine) tickUnseen() {
	t := time.NewTicker(unseenTick)
	defer t.Stop()
	for range t.C {
		if !e.tickOnce() {
			return
		}
	}
}

// tickOnce ticks the engine during unseenGrace, enters dormant power-save
// past unseenGrace, and tells whether tickUnseen should keep running.
func (e *mfEngine) tickOnce() bool {
	e.life.RLock()
	defer e.life.RUnlock()
	e.tickMu.Lock()
	e.mu.Lock()
	if e.closed || !e.playing {
		e.unseen = false
		e.mu.Unlock()
		e.tickMu.Unlock()
		return false
	}
	loaded := e.loaded
	e.mu.Unlock()

	idle := time.Since(time.Unix(0, e.pulled.Load()))
	if idle >= unseenGrace && loaded {
		e.mu.Lock()
		if e.closed || !e.playing {
			e.unseen = false
			e.mu.Unlock()
			e.tickMu.Unlock()
			return false
		}
		e.dormant.Store(true)
		e.unseen = false
		cb := e.onDormant
		e.mu.Unlock()
		if call(e.engine, engineHasAudio) == 0 {
			call(e.engine, enginePause)
			e.dormantPaused = true
		}
		e.tickMu.Unlock()
		if cb != nil {
			go cb()
		}
		return false
	}
	if idle >= 2*unseenTick {
		var pts int64
		call(e.engine, engineOnVideoStreamTick, uintptr(unsafe.Pointer(&pts)))
		e.unseenTicks.Add(1)
	}
	e.tickMu.Unlock()
	return true
}

func (e *mfEngine) Pause() {
	e.tickMu.Lock()
	e.dormantPaused = false
	e.dormant.Store(false)
	e.mu.Lock()
	e.playing = false
	e.mu.Unlock()
	e.tickMu.Unlock()
	call(e.engine, enginePause)
}

func (e *mfEngine) Seek(d time.Duration) {
	e.reseek, e.resought = false, 0
	e.seek(d)
}

func (e *mfEngine) seek(d time.Duration) {
	d = max(d, e.start)
	e.mu.Lock()
	if e.state == media.Ended {
		e.state = media.Ready
	}
	e.seekTo, e.seekSince, e.landed = d, time.Now(), false
	e.mu.Unlock()
	e.pictured = false
	if hr := callSetDouble(e.engine, engineSetCurrentTime, d.Seconds()); failed(hr) {
		e.mu.Lock()
		since := e.seekSince
		e.mu.Unlock()
		e.endSeek(since, fmt.Sprintf("SetCurrentTime failed: %#x", uint32(hr)))
	}
}

// endSeek lets go of the seek Seek made at since, unless another came or it
// landed meanwhile: Position is the engine's again, rather than the time
// sought, which no eventSeeked would ever let go of where the engine did
// not take the seek. A seek that left the picture far from its time is
// logged, with what tells the engine's side of it.
func (e *mfEngine) endSeek(since time.Time, why string) {
	at := callGetDouble(e.engine, engineGetCurrentTime)
	e.mu.Lock()
	if !e.seekSince.Equal(since) {
		e.mu.Unlock()
		return
	}
	to := e.seekTo
	e.seekSince = time.Time{}
	e.mu.Unlock()
	if why == "" && math.Abs(at-to.Seconds()) < 1 {
		return // it landed
	}
	if why == "" {
		why = "the engine did not seek"
	}
	var flags uint32
	if e.ex != 0 {
		call(e.ex, engineExSourceFlags, uintptr(unsafe.Pointer(&flags)))
	}
	log.Printf("mygo: Media Foundation did not seek to %v (%s): the video is at %.3fs; ready state %d, network state %d, seekable %s, source flags %#x",
		to, why, at, call(e.engine, engineGetReadyState), call(e.engine, engineGetNetworkState), e.seekable(), flags)
}

// seekable tells the times the engine can seek to, for the log.
func (e *mfEngine) seekable() string {
	var r uintptr
	if hr := call(e.engine, engineGetSeekable, uintptr(unsafe.Pointer(&r))); failed(hr) || r == 0 {
		return fmt.Sprintf("unknown (%#x)", uint32(hr))
	}
	defer free(&r)
	n := call(r, timeRangeGetLength)
	if n == 0 {
		return "none"
	}
	var b strings.Builder
	for i := range n {
		var from, to float64
		call(r, timeRangeGetStart, i, uintptr(unsafe.Pointer(&from)))
		call(r, timeRangeGetEnd, i, uintptr(unsafe.Pointer(&to)))
		fmt.Fprintf(&b, " %.3f-%.3fs", from, to)
	}
	return b.String()[1:]
}

// SetLoop has the engine play the video again from its start as it ends,
// which it does itself (loopBack): Media Foundation's loop plays it again
// from 0.
func (e *mfEngine) SetLoop(loop bool) {
	e.mu.Lock()
	e.loop = loop
	e.mu.Unlock()
}

// loopBack plays a looping video again from its start as it ended, off
// the thread of the event, unless the engine closed.
func (e *mfEngine) loopBack() {
	e.life.RLock()
	defer e.life.RUnlock()
	e.mu.Lock()
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return
	}
	callSetDouble(e.engine, engineSetCurrentTime, e.start.Seconds())
	call(e.engine, enginePlay)
}

func (e *mfEngine) SetRate(r float64) {
	e.mu.Lock()
	if r > 0 && !math.IsNaN(r) && !math.IsInf(r, 0) {
		e.rate = r
	}
	e.mu.Unlock()
	callSetDouble(e.engine, engineSetDefaultRate, r)
	callSetDouble(e.engine, engineSetPlaybackRate, r)
}

func (e *mfEngine) SetVolume(v float64) { callSetDouble(e.engine, engineSetVolume, v) }

func (e *mfEngine) SetMuted(m bool) { call(e.engine, engineSetMuted, boolArg(m)) }

func boolArg(b bool) uintptr {
	if b {
		return 1
	}
	return 0
}

// Close shuts the engine down and frees what it made. The handles of the
// shared textures close once nothing shows their surfaces.
func (e *mfEngine) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	e.wake = nil
	e.onDormant = nil
	p := e.player
	e.player = nil
	e.mu.Unlock()
	if p != nil {
		unseenPlayers.Delete(p)
	}
	e.life.Lock() // a loopBack under way
	defer e.life.Unlock()
	if e.engine != 0 {
		call(e.engine, engineShutdown)
	}
	e.release()
	return nil
}

func (e *mfEngine) release() {
	free(&e.ex)
	free(&e.engine)
	engines.Delete(e.id)
	if e.notify != 0 {
		notifyRelease(e.notify)
		e.notify = 0
	}
	hadFrames := e.staging != 0
	for i := range e.ring {
		if e.ring[i].tex != 0 {
			hadFrames = true
		}
		e.freeFrame(&e.ring[i])
	}
	free(&e.staging)
	if e.vdev != nil {
		if hadFrames {
			e.vdev.flush()
		}
		e.vdev.trimLater()
		e.vdev.put()
		e.vdev = nil
	}
}
