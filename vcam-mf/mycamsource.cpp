// mycamsource.cpp -- Media Foundation virtual camera custom media source.
//
// Implements "MyCam Camera" as an MF virtual camera (Windows 11 22000+). The
// source reads the newest committed frame from the MyCamVcam named file mapping
// produced by internal/virtualcam (ring contract: vcam_ring.h) and serves it as
// YUY2 video through the FrameServer custom-media-source contract, so Teams and
// Chromium see the camera through MFCreateVirtualCamera-created devices.
//
// Architecture (mirrors the Microsoft Windows-Camera VirtualCameraMediaSource
// sample, but in plain C++ COM -- no WinRT/wil):
//   - DllGetClassObject exposes an IClassFactory that produces
//     MyCamMediaSourceActivate (IMFActivate). Its COM CLSID string is what the
//     registerer passes as sourceId to MFCreateVirtualCamera.
//   - FrameServer CoCreates the activate, then ActivateObject() yields the
//     MyCamMediaSource (IMFMediaSourceEx + IMFGetService + IKsControl +
//     IMFSampleAllocatorControl). The single MyCamMediaStream serves frames:
//     FrameServer sets a sample allocator via SetDefaultAllocator, requests
//     samples via RequestSample, and receives them as MEMediaSample events on
//     the stream's event queue.
//
// Registered per-user (HKCU\Software\Classes) so no elevation is required;
// the virtual camera device itself is created at runtime by
// MFCreateVirtualCamera (see scripts/verify-vcam-mf.ps1).
//
// Windows-only. Build with MSVC: see scripts/build-vcam-mf.ps1.

#include <windows.h>
#include <propvarutil.h>
#include <ks.h>
#include <ksproxy.h>
#include <ksmedia.h>
#include <mfapi.h>
#include <mfidl.h>
#include <mfobjects.h>
#include <mferror.h>
#include <mfvirtualcamera.h>
#include <string.h>
#include <wchar.h>

// Shared C++ consumer of the MyCamVcam ring contract (RingReader +
// mycamEpochMs), used by both native backends.
#include "../internal/virtualcam/vcam_ring_reader.h"

// ---------------------------------------------------------------------------
// GUIDs and branding
// ---------------------------------------------------------------------------

// MyCam Camera MF source CLSID (the sourceId used with MFCreateVirtualCamera).
static const CLSID CLSID_MyCamCameraMF =
    {0xED86EA1F, 0x7950, 0x407B, {0x8C, 0x14, 0x1F, 0xE4, 0x0F, 0xD3, 0xA7, 0xC6}};

// IID_IKsControl and KSCAMERAPROFILE_Legacy are DECLARED by ksproxy.h and
// ksmedia.h but not exported by the SDK .lib files we link. We do not include
// initguid.h here (it would emit every DEFINE_GUID in the headers and collide
// with mfuuid.lib at link time), so define these two locally.
static const IID IID_IKsControl_Local =
    {0x28F54685, 0x06FD, 0x11D2, {0xB2, 0x7A, 0x00, 0xA0, 0xC9, 0x22, 0x31, 0x96}};
static const GUID KSCAMERAPROFILE_Legacy_Local =
    {0xB4894D81, 0x62B7, 0x4EEC, {0x87, 0x40, 0x80, 0x65, 0x8C, 0x4A, 0x9D, 0x3E}};

// String form of the CLSID, used as the virtual camera sourceId.
static const wchar_t *kSourceId =
    L"{ED86EA1F-7950-407B-8C14-1FE40FD3A7C6}";

static const wchar_t *kFriendlyName = L"MyCam Camera";

// Default geometry when the ring is not yet running (matches the receiver's
// internal/receiver/session.go default of 1280x720@30). The ring may be absent
// when consumer apps enumerate the camera, so a fixed default is exposed until
// the producer's ring is visible.
static const uint32_t kDefaultWidth = 1280;
static const uint32_t kDefaultHeight = 720;
static const uint32_t kDefaultFps = 30;

// Number of video frames the sample allocator is asked to hold.
static const DWORD kAllocatorFrames = 10;

// ---------------------------------------------------------------------------
// Locking + error helpers (classic COM, no exceptions)
// ---------------------------------------------------------------------------

class AutoLock {
public:
    explicit AutoLock(CRITICAL_SECTION *cs) : m_cs(cs) { EnterCriticalSection(m_cs); }
    ~AutoLock() { LeaveCriticalSection(m_cs); }
private:
    CRITICAL_SECTION *m_cs;
};

#define CHECKHR(expr) do { HRESULT _hr = (expr); if (FAILED(_hr)) return _hr; } while (0)

// Lightweight file trace for diagnosing FrameServer in-process activation.
// FrameServer hosts this DLL as NT AUTHORITY\LocalService (session 0), so a
// plain DebugView/OutputDebugString capture is invisible; this appends to a log
// file instead. Default location is the host process's temp directory (for
// FrameServer: C:\Windows\ServiceProfiles\LocalService\AppData\Local\Temp),
// overridable via the MYCAM_MF_TRACE environment variable.
static void MFTrace(const wchar_t *fmt, ...) {
    wchar_t path[MAX_PATH];
    wchar_t pathBuf[MAX_PATH];
    DWORD n = GetEnvironmentVariableW(L"MYCAM_MF_TRACE", pathBuf, MAX_PATH);
    if (n == 0 || n >= MAX_PATH) {
        n = GetTempPathW(MAX_PATH, path);
        if (n == 0 || n >= MAX_PATH) return;
        wcscat_s(path, L"mycam-vcam-mf.log");
    } else {
        wcscpy_s(path, pathBuf);
    }

    wchar_t msg[1024];
    va_list ap;
    va_start(ap, fmt);
    vswprintf_s(msg, 1024, fmt, ap);
    va_end(ap);

    SYSTEMTIME st;
    GetLocalTime(&st);
    wchar_t line[1200];
    swprintf_s(line, L"[%02u:%02u:%02u.%03u pid=%u tid=%u] %s\r\n",
               st.wHour, st.wMinute, st.wSecond, st.wMilliseconds,
               GetCurrentProcessId(), GetCurrentThreadId(), msg);

    HANDLE h = CreateFileW(path, FILE_APPEND_DATA,
                           FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE,
                           nullptr, OPEN_ALWAYS, FILE_ATTRIBUTE_NORMAL, nullptr);
    if (h == INVALID_HANDLE_VALUE) return;
    DWORD cb = static_cast<DWORD>(wcslen(line)) * sizeof(wchar_t);
    DWORD written = 0;
    WriteFile(h, line, cb, &written, nullptr);
    CloseHandle(h);
}

static void MFTraceGuid(const char *what, REFGUID g) {
    wchar_t s[40];
    if (StringFromGUID2(g, s, 40) != 0) {
        MFTrace(L"%hs = %s", what, s);
    }
}

// Fills a buffer with YUY2 black (Y=0x00 Cb=0x80 Y=0x00 Cr=0x80, vcam_ring.h).
static void FillBlack(BYTE *pData, DWORD cbData) {
    DWORD i = 0;
    for (; i + 3 < cbData; i += 4) {
        pData[i]     = 0x00;
        pData[i + 1] = 0x80;
        pData[i + 2] = 0x00;
        pData[i + 3] = 0x80;
    }
    for (; i < cbData; ++i) pData[i] = 0x00;
}

// ---------------------------------------------------------------------------
// Forward declarations
// ---------------------------------------------------------------------------

class MyCamMediaSource;
class MyCamMediaStream;

// ---------------------------------------------------------------------------
// MyCamMediaStream -- single video stream serving YUY2 frames from the ring.
// ---------------------------------------------------------------------------

class MyCamMediaStream : public IMFMediaStream2 {
public:
    MyCamMediaStream(MyCamMediaSource *pParent, DWORD dwStreamId);
    virtual ~MyCamMediaStream();

    // IUnknown
    STDMETHODIMP QueryInterface(REFIID riid, void **ppv) override;
    STDMETHODIMP_(ULONG) AddRef() override;
    STDMETHODIMP_(ULONG) Release() override;

    // IMFMediaEventGenerator
    STDMETHODIMP BeginGetEvent(IMFAsyncCallback *pCallback, IUnknown *punkState) override;
    STDMETHODIMP EndGetEvent(IMFAsyncResult *pResult, IMFMediaEvent **ppEvent) override;
    STDMETHODIMP GetEvent(DWORD dwFlags, IMFMediaEvent **ppEvent) override;
    STDMETHODIMP QueueEvent(MediaEventType met, REFGUID guidExtendedType,
                            HRESULT hrStatus, const PROPVARIANT *pvValue) override;

    // IMFMediaStream
    STDMETHODIMP GetMediaSource(IMFMediaSource **ppMediaSource) override;
    STDMETHODIMP GetStreamDescriptor(IMFStreamDescriptor **ppStreamDescriptor) override;
    STDMETHODIMP RequestSample(IUnknown *pToken) override;

    // IMFMediaStream2
    STDMETHODIMP SetStreamState(MF_STREAM_STATE state) override;
    STDMETHODIMP GetStreamState(MF_STREAM_STATE *pState) override;

    // Non-interface methods.
    HRESULT Initialize();
    HRESULT Start(IMFMediaType *pMediaType);      // selects + starts (queues MEStreamStarted)
    HRESULT Stop(BOOL bSendEvent);                // deselects + stops
    HRESULT Shutdown();
    HRESULT SetSampleAllocator(IMFVideoSampleAllocator *pAllocator);

    DWORD Id() const { return m_dwStreamId; }
    IMFMediaType *MediaType() { return m_spMediaType; }
    IMFAttributes *StreamAttributes() { return m_spAttributes; }

private:
    HRESULT _CheckShutdown();
    HRESULT _CreateMediaType(IMFMediaType **ppType);
    void _FillFrame(BYTE *pData, LONG pitch, DWORD cbLen);

    LONG m_ref;
    CRITICAL_SECTION m_lock;
    MyCamMediaSource *m_parent;      // AddRef'd; nulled in Shutdown to break the cycle
    DWORD m_dwStreamId;
    BOOL m_bSelected;
    BOOL m_bShutdown;
    MF_STREAM_STATE m_streamState;

    IMFMediaEventQueue *m_spEventQueue;
    IMFAttributes *m_spAttributes;          // stream attribute store (GetStreamAttributes)
    IMFStreamDescriptor *m_spStreamDesc;
    IMFVideoSampleAllocator *m_spSampleAllocator;
    BOOL m_bAllocatorInitialized;
    IMFMediaType *m_spMediaType;

    RingReader m_ring;
    ULONGLONG m_lastRingRetryMs;
    uint32_t m_width;
    uint32_t m_height;
    uint32_t m_fps;
    uint32_t m_frameBytes;
};

// ---------------------------------------------------------------------------
// MyCamMediaSource -- the media source exposed to FrameServer.
// ---------------------------------------------------------------------------

class MyCamMediaSource : public IMFMediaSourceEx,
                         public IMFGetService,
                         public IKsControl,
                         public IMFSampleAllocatorControl {
public:
    MyCamMediaSource();
    virtual ~MyCamMediaSource();

    // IUnknown
    STDMETHODIMP QueryInterface(REFIID riid, void **ppv) override;
    STDMETHODIMP_(ULONG) AddRef() override;
    STDMETHODIMP_(ULONG) Release() override;

    // IMFMediaEventGenerator
    STDMETHODIMP BeginGetEvent(IMFAsyncCallback *pCallback, IUnknown *punkState) override;
    STDMETHODIMP EndGetEvent(IMFAsyncResult *pResult, IMFMediaEvent **ppEvent) override;
    STDMETHODIMP GetEvent(DWORD dwFlags, IMFMediaEvent **ppEvent) override;
    STDMETHODIMP QueueEvent(MediaEventType met, REFGUID guidExtendedType,
                            HRESULT hrStatus, const PROPVARIANT *pvValue) override;

    // IMFMediaSource
    STDMETHODIMP CreatePresentationDescriptor(IMFPresentationDescriptor **ppPD) override;
    STDMETHODIMP GetCharacteristics(DWORD *pdwCharacteristics) override;
    STDMETHODIMP Pause() override;
    STDMETHODIMP Shutdown() override;
    STDMETHODIMP Start(IMFPresentationDescriptor *pPD, const GUID *pguidTimeFormat,
                       const PROPVARIANT *pvarStartPos) override;
    STDMETHODIMP Stop() override;

    // IMFMediaSourceEx
    STDMETHODIMP GetSourceAttributes(IMFAttributes **ppAttributes) override;
    STDMETHODIMP GetStreamAttributes(DWORD dwStreamIdentifier, IMFAttributes **ppAttributes) override;
    STDMETHODIMP SetD3DManager(IUnknown *pManager) override;

    // IMFGetService
    STDMETHODIMP GetService(REFGUID guidService, REFIID riid, LPVOID *ppvObject) override;

    // IKsControl
    STDMETHODIMP KsProperty(PKSPROPERTY pProperty, ULONG ulPropertyLength,
                            LPVOID pPropertyData, ULONG ulDataLength,
                            ULONG *pBytesReturned) override;
    STDMETHODIMP KsMethod(PKSMETHOD pMethod, ULONG ulMethodLength,
                          LPVOID pMethodData, ULONG ulDataLength,
                          ULONG *pBytesReturned) override;
    STDMETHODIMP KsEvent(PKSEVENT pEvent, ULONG ulEventLength,
                         LPVOID pEventData, ULONG ulDataLength,
                         ULONG *pBytesReturned) override;

    // IMFSampleAllocatorControl
    STDMETHODIMP SetDefaultAllocator(DWORD dwOutputStreamID, IUnknown *pAllocator) override;
    STDMETHODIMP GetAllocatorUsage(DWORD dwOutputStreamID, DWORD *pdwInputStreamID,
                                   MFSampleAllocatorUsage *peUsage) override;

    // Non-interface method.
    HRESULT Initialize(IMFAttributes *pActivateAttributes);

private:
    enum SourceState { SrcInvalid, SrcStopped, SrcStarted, SrcShutdown };

    HRESULT _CheckShutdown();
    HRESULT _CreateSourceAttributes(IMFAttributes *pActivateAttributes);
    HRESULT _CreatePresentationDescriptor();
    MyCamMediaStream *_GetStreamById(DWORD dwStreamId);

    LONG m_ref;
    CRITICAL_SECTION m_lock;
    SourceState m_state;
    BOOL m_initialized;

    IMFMediaEventQueue *m_spEventQueue;
    IMFAttributes *m_spSourceAttributes;
    IMFPresentationDescriptor *m_spPresentationDescriptor;
    MyCamMediaStream *m_stream;      // single stream (owned; deleted in Shutdown)
};

// ---------------------------------------------------------------------------
// MyCamMediaSourceActivate -- IMFActivate returned by CoCreateInstance.
// ---------------------------------------------------------------------------

class MyCamMediaSourceActivate : public IMFActivate {
public:
    MyCamMediaSourceActivate();
    virtual ~MyCamMediaSourceActivate();

    // IUnknown
    STDMETHODIMP QueryInterface(REFIID riid, void **ppv) override;
    STDMETHODIMP_(ULONG) AddRef() override;
    STDMETHODIMP_(ULONG) Release() override;

    // IMFActivate
    STDMETHODIMP ActivateObject(REFIID riid, void **ppv) override;
    STDMETHODIMP ShutdownObject() override;
    STDMETHODIMP DetachObject() override;

    // IMFAttributes (all forwarded to an internal store)
    STDMETHODIMP GetItem(REFGUID guidKey, PROPVARIANT *pValue) override;
    STDMETHODIMP GetItemType(REFGUID guidKey, MF_ATTRIBUTE_TYPE *pType) override;
    STDMETHODIMP CompareItem(REFGUID guidKey, REFPROPVARIANT Value, BOOL *pbResult) override;
    STDMETHODIMP Compare(IMFAttributes *pTheirs, MF_ATTRIBUTES_MATCH_TYPE MatchType, BOOL *pbResult) override;
    STDMETHODIMP GetUINT32(REFGUID guidKey, UINT32 *punValue) override;
    STDMETHODIMP GetUINT64(REFGUID guidKey, UINT64 *punValue) override;
    STDMETHODIMP GetDouble(REFGUID guidKey, double *pfValue) override;
    STDMETHODIMP GetGUID(REFGUID guidKey, GUID *pguidValue) override;
    STDMETHODIMP GetStringLength(REFGUID guidKey, UINT32 *pcchLength) override;
    STDMETHODIMP GetString(REFGUID guidKey, LPWSTR pwszValue, UINT32 cchBufSize, UINT32 *pcchLength) override;
    STDMETHODIMP GetAllocatedString(REFGUID guidKey, LPWSTR *ppwszValue, UINT32 *pcchLength) override;
    STDMETHODIMP GetBlobSize(REFGUID guidKey, UINT32 *pcbBlobSize) override;
    STDMETHODIMP GetBlob(REFGUID guidKey, UINT8 *pBuf, UINT32 cbBufSize, UINT32 *pcbBlobSize) override;
    STDMETHODIMP GetAllocatedBlob(REFGUID guidKey, UINT8 **ppBuf, UINT32 *pcbSize) override;
    STDMETHODIMP GetUnknown(REFGUID guidKey, REFIID riid, LPVOID *ppv) override;
    STDMETHODIMP SetItem(REFGUID guidKey, REFPROPVARIANT Value) override;
    STDMETHODIMP DeleteItem(REFGUID guidKey) override;
    STDMETHODIMP DeleteAllItems() override;
    STDMETHODIMP SetUINT32(REFGUID guidKey, UINT32 unValue) override;
    STDMETHODIMP SetUINT64(REFGUID guidKey, UINT64 unValue) override;
    STDMETHODIMP SetDouble(REFGUID guidKey, double fValue) override;
    STDMETHODIMP SetGUID(REFGUID guidKey, REFGUID guidValue) override;
    STDMETHODIMP SetString(REFGUID guidKey, LPCWSTR wszValue) override;
    STDMETHODIMP SetBlob(REFGUID guidKey, const UINT8 *pBuf, UINT32 cbBufSize) override;
    STDMETHODIMP SetUnknown(REFGUID guidKey, IUnknown *pUnknown) override;
    STDMETHODIMP LockStore() override;
    STDMETHODIMP UnlockStore() override;
    STDMETHODIMP GetCount(UINT32 *pcItems) override;
    STDMETHODIMP GetItemByIndex(UINT32 unIndex, GUID *pguidKey, PROPVARIANT *pValue) override;
    STDMETHODIMP CopyAllItems(IMFAttributes *pDest) override;

    // Non-interface method.
    HRESULT Initialize();

private:
    LONG m_ref;
    IMFAttributes *m_spAttributes;
    MyCamMediaSource *m_pSource;    // created by ActivateObject; nulled by DetachObject
};

// ---------------------------------------------------------------------------
// MyCamMediaStream implementation
// ---------------------------------------------------------------------------

MyCamMediaStream::MyCamMediaStream(MyCamMediaSource *pParent, DWORD dwStreamId)
    : m_ref(1),
      m_parent(pParent),
      m_dwStreamId(dwStreamId),
      m_bSelected(FALSE),
      m_bShutdown(FALSE),
      m_streamState(MF_STREAM_STATE_STOPPED),
      m_spEventQueue(nullptr),
      m_spAttributes(nullptr),
      m_spStreamDesc(nullptr),
      m_spSampleAllocator(nullptr),
      m_bAllocatorInitialized(FALSE),
      m_spMediaType(nullptr),
      m_lastRingRetryMs(0),
      m_width(kDefaultWidth),
      m_height(kDefaultHeight),
      m_fps(kDefaultFps),
      m_frameBytes(kDefaultWidth * 2 * kDefaultHeight) {
    if (m_parent != nullptr) m_parent->AddRef();
    InitializeCriticalSection(&m_lock);
}

MyCamMediaStream::~MyCamMediaStream() {
    DeleteCriticalSection(&m_lock);
}

STDMETHODIMP MyCamMediaStream::QueryInterface(REFIID riid, void **ppv) {
    if (ppv == nullptr) return E_POINTER;
    *ppv = nullptr;
    if (riid == IID_IUnknown || riid == IID_IMFMediaStream || riid == IID_IMFMediaStream2) {
        *ppv = static_cast<IMFMediaStream2 *>(this);
    } else if (riid == IID_IMFMediaEventGenerator) {
        *ppv = static_cast<IMFMediaEventGenerator *>(this);
    } else {
        return E_NOINTERFACE;
    }
    AddRef();
    return S_OK;
}

STDMETHODIMP_(ULONG) MyCamMediaStream::AddRef() {
    return static_cast<ULONG>(InterlockedIncrement(&m_ref));
}

STDMETHODIMP_(ULONG) MyCamMediaStream::Release() {
    LONG r = InterlockedDecrement(&m_ref);
    if (r == 0) delete this;
    return static_cast<ULONG>(r);
}

HRESULT MyCamMediaStream::_CheckShutdown() {
    if (m_bShutdown) return MF_E_SHUTDOWN;
    if (m_spEventQueue == nullptr) return E_UNEXPECTED;
    return S_OK;
}

HRESULT MyCamMediaStream::_CreateMediaType(IMFMediaType **ppType) {
    IMFMediaType *mt = nullptr;
    CHECKHR(MFCreateMediaType(&mt));
    HRESULT hr = S_OK;
    do {
        CHECKHR(mt->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video));
        CHECKHR(mt->SetGUID(MF_MT_SUBTYPE, MFVideoFormat_YUY2));
        CHECKHR(mt->SetUINT32(MF_MT_INTERLACE_MODE, MFVideoInterlace_Progressive));
        CHECKHR(mt->SetUINT32(MF_MT_ALL_SAMPLES_INDEPENDENT, TRUE));
        CHECKHR(MFSetAttributeSize(mt, MF_MT_FRAME_SIZE, m_width, m_height));
        CHECKHR(MFSetAttributeRatio(mt, MF_MT_FRAME_RATE, m_fps, 1));
        CHECKHR(mt->SetUINT32(MF_MT_AVG_BITRATE, m_width * m_height * 2 * 8 * m_fps));
        CHECKHR(MFSetAttributeRatio(mt, MF_MT_PIXEL_ASPECT_RATIO, 1, 1));
        MFTrace(L"_CreateMediaType: YUY2 %ux%u@%u fps", m_width, m_height, m_fps);
        *ppType = mt;
        return S_OK;
    } while (false);
    mt->Release();
    return hr;
}

HRESULT MyCamMediaStream::Initialize() {
    AutoLock lock(&m_lock);

    // Probe the ring for live geometry; fall back to the fixed default.
    m_ring.open();
    if (m_ring.valid()) {
        uint32_t w = m_ring.width();
        uint32_t h = m_ring.height();
        uint32_t f = m_ring.fps();
        if (w > 0 && h > 0 && m_ring.frameBytes() == w * 2 * h) {
            m_width = w;
            m_height = h;
            m_frameBytes = w * 2 * h;
        }
        if (f > 0) m_fps = f;
    }

    IMFMediaType *mt = nullptr;
    CHECKHR(_CreateMediaType(&mt));

    IMFMediaType *mediaTypes[1] = { mt };

    CHECKHR(MFCreateEventQueue(&m_spEventQueue));
    CHECKHR(MFCreateAttributes(&m_spAttributes, 10));

    // Stream attribute store + stream descriptor: FrameServer contract
    // (PINNAME_VIDEO_CAPTURE, stream id, shared frame-server flag, color).
    CHECKHR(m_spAttributes->SetGUID(MF_DEVICESTREAM_STREAM_CATEGORY, PINNAME_VIDEO_CAPTURE));
    CHECKHR(m_spAttributes->SetUINT32(MF_DEVICESTREAM_STREAM_ID, m_dwStreamId));
    CHECKHR(m_spAttributes->SetUINT32(MF_DEVICESTREAM_FRAMESERVER_SHARED, 1));
    CHECKHR(m_spAttributes->SetUINT32(MF_DEVICESTREAM_ATTRIBUTE_FRAMESOURCE_TYPES, MFFrameSourceTypes_Color));

    CHECKHR(MFCreateStreamDescriptor(m_dwStreamId, 1, mediaTypes, &m_spStreamDesc));
    if (m_spStreamDesc != nullptr) {
        CHECKHR(m_spStreamDesc->SetGUID(MF_DEVICESTREAM_STREAM_CATEGORY, PINNAME_VIDEO_CAPTURE));
        CHECKHR(m_spStreamDesc->SetUINT32(MF_DEVICESTREAM_STREAM_ID, m_dwStreamId));
        CHECKHR(m_spStreamDesc->SetUINT32(MF_DEVICESTREAM_FRAMESERVER_SHARED, 1));
        CHECKHR(m_spStreamDesc->SetUINT32(MF_DEVICESTREAM_ATTRIBUTE_FRAMESOURCE_TYPES, MFFrameSourceTypes_Color));

        IMFMediaTypeHandler *mth = nullptr;
        HRESULT hr = m_spStreamDesc->GetMediaTypeHandler(&mth);
        if (SUCCEEDED(hr)) {
            hr = mth->SetCurrentMediaType(mt);
            mth->Release();
        }
        if (FAILED(hr)) {
            mt->Release();
            return hr;
        }
    }

    m_spMediaType = mt;  // keep a reference for sample pacing/geometry
    MFTrace(L"MyCamMediaStream::Initialize: %ux%u@%u frameBytes=%u ring=%d",
            m_width, m_height, m_fps, m_frameBytes, m_ring.valid() ? 1 : 0);
    return S_OK;
}

// IMFMediaEventGenerator
STDMETHODIMP MyCamMediaStream::BeginGetEvent(IMFAsyncCallback *pCallback, IUnknown *punkState) {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    return m_spEventQueue->BeginGetEvent(pCallback, punkState);
}

STDMETHODIMP MyCamMediaStream::EndGetEvent(IMFAsyncResult *pResult, IMFMediaEvent **ppEvent) {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    return m_spEventQueue->EndGetEvent(pResult, ppEvent);
}

STDMETHODIMP MyCamMediaStream::GetEvent(DWORD dwFlags, IMFMediaEvent **ppEvent) {
    if (ppEvent == nullptr) return E_POINTER;
    IMFMediaEventQueue *q = nullptr;
    {
        AutoLock lock(&m_lock);
        CHECKHR(_CheckShutdown());
        q = m_spEventQueue;
        if (q != nullptr) q->AddRef();
    }
    HRESULT hr = q != nullptr ? q->GetEvent(dwFlags, ppEvent) : E_UNEXPECTED;
    if (q != nullptr) q->Release();
    return hr;
}

STDMETHODIMP MyCamMediaStream::QueueEvent(MediaEventType met, REFGUID guidExtendedType,
                                          HRESULT hrStatus, const PROPVARIANT *pvValue) {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    return m_spEventQueue->QueueEventParamVar(met, guidExtendedType, hrStatus, pvValue);
}

// IMFMediaStream
STDMETHODIMP MyCamMediaStream::GetMediaSource(IMFMediaSource **ppMediaSource) {
    if (ppMediaSource == nullptr) return E_POINTER;
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    if (m_parent == nullptr) return MF_E_SHUTDOWN;
    *ppMediaSource = m_parent;
    m_parent->AddRef();
    return S_OK;
}

STDMETHODIMP MyCamMediaStream::GetStreamDescriptor(IMFStreamDescriptor **ppStreamDescriptor) {
    if (ppStreamDescriptor == nullptr) return E_POINTER;
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    if (m_spStreamDesc == nullptr) return E_UNEXPECTED;
    *ppStreamDescriptor = m_spStreamDesc;
    m_spStreamDesc->AddRef();
    return S_OK;
}

void MyCamMediaStream::_FillFrame(BYTE *pData, LONG pitch, DWORD cbLen) {
    // The producer may (re)start after this stream activated; re-open the ring
    // on a throttled interval when it is not currently attached.
    if (!m_ring.valid()) {
        ULONGLONG now = mycamEpochMs();
        if (m_lastRingRetryMs == 0 || (now - m_lastRingRetryMs) >= 1000) {
            m_lastRingRetryMs = now;
            m_ring.open();
        }
    }

    // Watchdog: the producer's heartbeat is system epoch ms; deliver black
    // when the producer has not committed within 2 seconds (vcam_ring.h).
    bool producerFresh = false;
    if (m_ring.valid()) {
        uint64_t lw = m_ring.lastWriteMs();
        uint64_t now = mycamEpochMs();
        producerFresh = lw != 0 && (now - lw) < 2000;
    }

    const uint8_t *src = producerFresh ? m_ring.latest() : nullptr;
    const uint32_t stride = m_width * 2;
    LONG dstPitch = (pitch > 0) ? pitch : static_cast<LONG>(stride);

    if (src != nullptr && m_ring.frameBytes() == m_frameBytes && m_frameBytes > 0) {
        // Copy row by row so a padded pitch never skews subsequent rows.
        for (uint32_t y = 0; y < m_height; ++y) {
            const uint8_t *srow = src + static_cast<size_t>(y) * stride;
            BYTE *drow = pData + static_cast<size_t>(y) * dstPitch;
            memcpy(drow, srow, stride);
        }
        if (static_cast<DWORD>(m_height * dstPitch) < cbLen) {
            FillBlack(pData + static_cast<size_t>(m_height) * dstPitch,
                      cbLen - static_cast<DWORD>(m_height) * dstPitch);
        }
    } else {
        FillBlack(pData, cbLen);
    }
}

STDMETHODIMP MyCamMediaStream::RequestSample(IUnknown *pToken) {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());

    if (m_streamState != MF_STREAM_STATE_RUNNING) {
        MFTrace(L"RequestSample: REJECTED state=%d (not running)", static_cast<int>(m_streamState));
        return MF_E_INVALIDREQUEST;
    }
    if (m_spSampleAllocator == nullptr) {
        MFTrace(L"RequestSample: REJECTED no allocator");
        return E_POINTER;  // allocator not set (FrameServer has not called SetDefaultAllocator)
    }

    IMFSample *pSample = nullptr;
    HRESULT hrAlloc = m_spSampleAllocator->AllocateSample(&pSample);
    if (FAILED(hrAlloc)) {
        MFTrace(L"RequestSample: AllocateSample failed hr=0x%08lX", static_cast<unsigned long>(hrAlloc));
        return hrAlloc;
    }

    HRESULT hr = S_OK;
    do {
        IMFMediaBuffer *pBuffer = nullptr;
        hr = pSample->GetBufferByIndex(0, &pBuffer);
        if (FAILED(hr)) break;

        IMF2DBuffer2 *pBuf2D = nullptr;
        hr = pBuffer->QueryInterface(IID_IMF2DBuffer2, reinterpret_cast<void **>(&pBuf2D));
        pBuffer->Release();
        if (FAILED(hr)) break;

        BYTE *pData = nullptr;
        LONG pitch = 0;
        BYTE *pStart = nullptr;
        DWORD cbLen = 0;
        hr = pBuf2D->Lock2DSize(MF2DBuffer_LockFlags_Write, &pData, &pitch, &pStart, &cbLen);
        if (SUCCEEDED(hr)) {
            _FillFrame(pData, pitch, cbLen);
            pBuf2D->Unlock2D();
        }
        pBuf2D->Release();
        if (FAILED(hr)) break;

        CHECKHR(pSample->SetSampleTime(MFGetSystemTime()));
        CHECKHR(pSample->SetSampleDuration(10000000LL / m_fps));
        if (pToken != nullptr) {
            CHECKHR(pSample->SetUnknown(MFSampleExtension_Token, pToken));
        }
        hr = m_spEventQueue->QueueEventParamUnk(MEMediaSample, GUID_NULL, S_OK, pSample);
        MFTrace(L"RequestSample: queued MEMediaSample hr=0x%08lX", static_cast<unsigned long>(hr));
    } while (false);

    pSample->Release();
    return hr;
}

// IMFMediaStream2
STDMETHODIMP MyCamMediaStream::SetStreamState(MF_STREAM_STATE state) {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    if (m_streamState == state) return S_OK;

    switch (state) {
    case MF_STREAM_STATE_PAUSED:
        if (m_streamState != MF_STREAM_STATE_RUNNING) return MF_E_INVALID_STATE_TRANSITION;
        m_streamState = MF_STREAM_STATE_PAUSED;
        break;
    case MF_STREAM_STATE_RUNNING:
        if (m_streamState != MF_STREAM_STATE_PAUSED && m_streamState != MF_STREAM_STATE_STOPPED) {
            return MF_E_INVALID_STATE_TRANSITION;
        }
        m_streamState = MF_STREAM_STATE_RUNNING;
        break;
    case MF_STREAM_STATE_STOPPED:
        m_streamState = MF_STREAM_STATE_STOPPED;
        break;
    default:
        return MF_E_INVALID_STATE_TRANSITION;
    }
    return S_OK;
}

STDMETHODIMP MyCamMediaStream::GetStreamState(MF_STREAM_STATE *pState) {
    if (pState == nullptr) return E_POINTER;
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    *pState = m_streamState;
    return S_OK;
}

// Non-interface methods
HRESULT MyCamMediaStream::Start(IMFMediaType *pMediaType) {
    AutoLock lock(&m_lock);
    if (pMediaType == nullptr) {
        MFTrace(L"Stream::Start: pMediaType == NULL (rejecting)");
        return E_INVALIDARG;
    }

    GUID subtype = GUID_NULL;
    UINT32 w = 0, h = 0, fps = 0, fpsDen = 0;
    if (pMediaType != nullptr) {
        pMediaType->GetGUID(MF_MT_SUBTYPE, &subtype);
        MFGetAttributeSize(pMediaType, MF_MT_FRAME_SIZE, &w, &h);
        MFGetAttributeRatio(pMediaType, MF_MT_FRAME_RATE, &fps, &fpsDen);
    }
    wchar_t sub[40];
    StringFromGUID2(subtype, sub, 40);
    MFTrace(L"Stream::Start: subtype=%s size=%ux%u fps=%u/%u", sub, w, h, fps, fpsDen);

    if (m_spMediaType == nullptr && pMediaType != nullptr) {
        m_spMediaType = pMediaType;
        pMediaType->AddRef();
    }
    m_bSelected = TRUE;
    m_streamState = MF_STREAM_STATE_RUNNING;

    // FrameServer provides the allocator; initialize it with our media type so
    // AllocateSample succeeds (mirrors the MS SimpleMediaStream sample).
    if (m_spSampleAllocator != nullptr && !m_bAllocatorInitialized && m_spMediaType != nullptr) {
        HRESULT hrInit = m_spSampleAllocator->InitializeSampleAllocator(kAllocatorFrames, m_spMediaType);
        MFTrace(L"Stream::Start: InitializeSampleAllocator hr=0x%08lX", static_cast<unsigned long>(hrInit));
        if (SUCCEEDED(hrInit)) {
            m_bAllocatorInitialized = TRUE;
        } else {
            CHECKHR(hrInit);
        }
    }

    // The FrameServer provides the allocator; nothing to create here.
    CHECKHR(m_spEventQueue->QueueEventParamVar(MEStreamStarted, GUID_NULL, S_OK, nullptr));
    return S_OK;
}

HRESULT MyCamMediaStream::Stop(BOOL bSendEvent) {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    m_bSelected = FALSE;
    m_streamState = MF_STREAM_STATE_STOPPED;
    m_bAllocatorInitialized = FALSE;
    if (bSendEvent) {
        CHECKHR(m_spEventQueue->QueueEventParamVar(MEStreamStopped, GUID_NULL, S_OK, nullptr));
    }
    return S_OK;
}

HRESULT MyCamMediaStream::Shutdown() {
    AutoLock lock(&m_lock);
    m_bShutdown = TRUE;
    m_streamState = MF_STREAM_STATE_STOPPED;

    if (m_parent != nullptr) {
        m_parent->Release();
        m_parent = nullptr;
    }
    if (m_spEventQueue != nullptr) {
        m_spEventQueue->Shutdown();
        m_spEventQueue->Release();
        m_spEventQueue = nullptr;
    }
    if (m_spAttributes != nullptr) {
        m_spAttributes->Release();
        m_spAttributes = nullptr;
    }
    if (m_spStreamDesc != nullptr) {
        m_spStreamDesc->Release();
        m_spStreamDesc = nullptr;
    }
    if (m_spSampleAllocator != nullptr) {
        m_spSampleAllocator->Release();
        m_spSampleAllocator = nullptr;
    }
    if (m_spMediaType != nullptr) {
        m_spMediaType->Release();
        m_spMediaType = nullptr;
    }
    m_ring.close();
    return S_OK;
}

HRESULT MyCamMediaStream::SetSampleAllocator(IMFVideoSampleAllocator *pAllocator) {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    if (m_streamState == MF_STREAM_STATE_RUNNING) {
        return MF_E_INVALIDREQUEST;  // cannot change allocator while streaming
    }
    if (m_spSampleAllocator != nullptr) {
        m_spSampleAllocator->Release();
    }
    m_spSampleAllocator = pAllocator;
    m_bAllocatorInitialized = FALSE;
    if (pAllocator != nullptr) pAllocator->AddRef();
    return S_OK;
}

// ---------------------------------------------------------------------------
// MyCamMediaSource implementation
// ---------------------------------------------------------------------------

MyCamMediaSource::MyCamMediaSource()
    : m_ref(1),
      m_state(SrcInvalid),
      m_initialized(FALSE),
      m_spEventQueue(nullptr),
      m_spSourceAttributes(nullptr),
      m_spPresentationDescriptor(nullptr),
      m_stream(nullptr) {
    InitializeCriticalSection(&m_lock);
}

MyCamMediaSource::~MyCamMediaSource() {
    DeleteCriticalSection(&m_lock);
}

STDMETHODIMP MyCamMediaSource::QueryInterface(REFIID riid, void **ppv) {
    if (ppv == nullptr) return E_POINTER;
    *ppv = nullptr;
    if (riid == IID_IUnknown || riid == IID_IMFMediaSource || riid == IID_IMFMediaSourceEx) {
        *ppv = static_cast<IMFMediaSourceEx *>(this);
    } else if (riid == IID_IMFMediaEventGenerator) {
        *ppv = static_cast<IMFMediaEventGenerator *>(this);
    } else if (riid == IID_IMFGetService) {
        *ppv = static_cast<IMFGetService *>(this);
    } else if (riid == IID_IKsControl_Local) {
        *ppv = static_cast<IKsControl *>(this);
    } else if (riid == IID_IMFSampleAllocatorControl) {
        *ppv = static_cast<IMFSampleAllocatorControl *>(this);
    } else {
        return E_NOINTERFACE;
    }
    AddRef();
    return S_OK;
}

STDMETHODIMP_(ULONG) MyCamMediaSource::AddRef() {
    return static_cast<ULONG>(InterlockedIncrement(&m_ref));
}

STDMETHODIMP_(ULONG) MyCamMediaSource::Release() {
    LONG r = InterlockedDecrement(&m_ref);
    if (r == 0) delete this;
    return static_cast<ULONG>(r);
}

HRESULT MyCamMediaSource::_CheckShutdown() {
    if (m_state == SrcShutdown) return MF_E_SHUTDOWN;
    if (m_spEventQueue == nullptr || m_stream == nullptr) return E_UNEXPECTED;
    return S_OK;
}

HRESULT MyCamMediaSource::_CreateSourceAttributes(IMFAttributes *pActivateAttributes) {
    CHECKHR(MFCreateAttributes(&m_spSourceAttributes, 3));
    if (pActivateAttributes != nullptr) {
        CHECKHR(pActivateAttributes->CopyAllItems(m_spSourceAttributes));
    }

    // A legacy sensor profile is mandatory so non-profile-aware apps (Teams,
    // Chromium, Windows Camera) can still use the camera with a degraded
    // feature set (mirrors the Microsoft sample).
    IMFMediaSourceEx *self = this;
    UNREFERENCED_PARAMETER(self);

    IMFSensorProfileCollection *profileCollection = nullptr;
    IMFSensorProfile *profile = nullptr;
    HRESULT hr = MFCreateSensorProfileCollection(&profileCollection);
    if (SUCCEEDED(hr)) {
        hr = MFCreateSensorProfile(KSCAMERAPROFILE_Legacy_Local, 0, nullptr, &profile);
    }
    if (SUCCEEDED(hr) && profile != nullptr) {
        hr = profile->AddProfileFilter(0, L"((RES==;FRT<=30,1;SUT==))");
    }
    if (SUCCEEDED(hr)) {
        hr = profileCollection->AddProfile(profile);
    }
    if (SUCCEEDED(hr)) {
        hr = m_spSourceAttributes->SetUnknown(MF_DEVICEMFT_SENSORPROFILE_COLLECTION, profileCollection);
    }
    if (profile != nullptr) profile->Release();
    if (profileCollection != nullptr) profileCollection->Release();
    return hr;
}

HRESULT MyCamMediaSource::_CreatePresentationDescriptor() {
    IMFStreamDescriptor *sd = nullptr;
    CHECKHR(m_stream->GetStreamDescriptor(&sd));
    HRESULT hr = MFCreatePresentationDescriptor(1, &sd, &m_spPresentationDescriptor);
    sd->Release();
    if (SUCCEEDED(hr)) {
        // The single video stream is selected by default so clones handed to
        // FrameServer/SourceReader start it immediately.
        hr = m_spPresentationDescriptor->SelectStream(0);
    }
    return hr;
}

MyCamMediaStream *MyCamMediaSource::_GetStreamById(DWORD dwStreamId) {
    if (m_stream != nullptr && m_stream->Id() == dwStreamId) return m_stream;
    return nullptr;
}

HRESULT MyCamMediaSource::Initialize(IMFAttributes *pActivateAttributes) {
    AutoLock lock(&m_lock);
    MFTrace(L"MyCamMediaSource::Initialize entered");
    if (m_initialized) return MF_E_ALREADY_INITIALIZED;

    CHECKHR(MFCreateEventQueue(&m_spEventQueue));
    HRESULT hr = _CreateSourceAttributes(pActivateAttributes);
    MFTrace(L"Initialize: _CreateSourceAttributes hr=0x%08lX", static_cast<unsigned long>(hr));
    CHECKHR(hr);

    m_stream = new MyCamMediaStream(this, 0);
    if (m_stream == nullptr) {
        m_spEventQueue->Shutdown();
        m_spEventQueue->Release();
        m_spEventQueue = nullptr;
        return E_OUTOFMEMORY;
    }
    m_stream->AddRef();  // source owns one reference; stream holds a back-ref too
    CHECKHR(m_stream->Initialize());
    hr = _CreatePresentationDescriptor();
    MFTrace(L"Initialize: _CreatePresentationDescriptor hr=0x%08lX", static_cast<unsigned long>(hr));
    CHECKHR(hr);

    m_state = SrcStopped;
    m_initialized = TRUE;
    MFTrace(L"MyCamMediaSource::Initialize done");
    return S_OK;
}

// IMFMediaEventGenerator
STDMETHODIMP MyCamMediaSource::BeginGetEvent(IMFAsyncCallback *pCallback, IUnknown *punkState) {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    return m_spEventQueue->BeginGetEvent(pCallback, punkState);
}

STDMETHODIMP MyCamMediaSource::EndGetEvent(IMFAsyncResult *pResult, IMFMediaEvent **ppEvent) {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    return m_spEventQueue->EndGetEvent(pResult, ppEvent);
}

STDMETHODIMP MyCamMediaSource::GetEvent(DWORD dwFlags, IMFMediaEvent **ppEvent) {
    if (ppEvent == nullptr) return E_POINTER;
    IMFMediaEventQueue *q = nullptr;
    {
        AutoLock lock(&m_lock);
        CHECKHR(_CheckShutdown());
        q = m_spEventQueue;
        if (q != nullptr) q->AddRef();
    }
    HRESULT hr = q != nullptr ? q->GetEvent(dwFlags, ppEvent) : E_UNEXPECTED;
    if (q != nullptr) q->Release();
    return hr;
}

STDMETHODIMP MyCamMediaSource::QueueEvent(MediaEventType met, REFGUID guidExtendedType,
                                         HRESULT hrStatus, const PROPVARIANT *pvValue) {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    return m_spEventQueue->QueueEventParamVar(met, guidExtendedType, hrStatus, pvValue);
}

// IMFMediaSource
STDMETHODIMP MyCamMediaSource::CreatePresentationDescriptor(IMFPresentationDescriptor **ppPD) {
    if (ppPD == nullptr) return E_POINTER;
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    if (m_spPresentationDescriptor == nullptr) return E_UNEXPECTED;
    return m_spPresentationDescriptor->Clone(ppPD);
}

STDMETHODIMP MyCamMediaSource::GetCharacteristics(DWORD *pdwCharacteristics) {
    if (pdwCharacteristics == nullptr) return E_POINTER;
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    *pdwCharacteristics = MFMEDIASOURCE_IS_LIVE;
    return S_OK;
}

STDMETHODIMP MyCamMediaSource::Pause() {
    // Live capture source: pause is not supported.
    return MF_E_INVALID_STATE_TRANSITION;
}

STDMETHODIMP MyCamMediaSource::Shutdown() {
    AutoLock lock(&m_lock);
    if (m_state == SrcShutdown) return S_OK;
    m_state = SrcShutdown;

    if (m_spEventQueue != nullptr) {
        m_spEventQueue->Shutdown();
        m_spEventQueue->Release();
        m_spEventQueue = nullptr;
    }
    if (m_spSourceAttributes != nullptr) {
        m_spSourceAttributes->Release();
        m_spSourceAttributes = nullptr;
    }
    if (m_spPresentationDescriptor != nullptr) {
        m_spPresentationDescriptor->Release();
        m_spPresentationDescriptor = nullptr;
    }
    if (m_stream != nullptr) {
        m_stream->Shutdown();
        m_stream->Release();
        m_stream = nullptr;
    }
    return S_OK;
}

STDMETHODIMP MyCamMediaSource::Start(IMFPresentationDescriptor *pPD,
                                     const GUID *pguidTimeFormat,
                                     const PROPVARIANT *pvarStartPos) {
    if (pPD == nullptr || pvarStartPos == nullptr) return E_INVALIDARG;
    if (pguidTimeFormat != nullptr && *pguidTimeFormat != GUID_NULL) {
        return MF_E_UNSUPPORTED_TIME_FORMAT;
    }

    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    if (m_state == SrcInvalid) return MF_E_INVALID_STATE_TRANSITION;

    DWORD count = 0;
    CHECKHR(pPD->GetStreamDescriptorCount(&count));
    if (count != 1) return E_INVALIDARG;

    for (DWORD i = 0; i < count; ++i) {
        BOOL selected = FALSE;
        IMFStreamDescriptor *sd = nullptr;
        HRESULT hr = pPD->GetStreamDescriptorByIndex(i, &selected, &sd);
        if (FAILED(hr)) continue;
        if (selected) {
            DWORD sid = 0;
            sd->GetStreamIdentifier(&sid);
            MyCamMediaStream *stream = _GetStreamById(sid);
            if (stream != nullptr) {
                // Forward the caller's current media type.
                IMFMediaTypeHandler *mth = nullptr;
                IMFMediaType *mt = nullptr;
                HRESULT hrMth = sd->GetMediaTypeHandler(&mth);
                HRESULT hrGet = E_FAIL;
                if (SUCCEEDED(hrMth)) {
                    hrGet = mth->GetCurrentMediaType(&mt);
                    MFTrace(L"Source::Start: GetCurrentMediaType hr=0x%08lX mt=%p",
                            static_cast<unsigned long>(hrGet), mt);
                    mth->Release();
                } else {
                    MFTrace(L"Source::Start: GetMediaTypeHandler hr=0x%08lX",
                            static_cast<unsigned long>(hrMth));
                }
                CHECKHR(m_spEventQueue->QueueEventParamUnk(
                    MENewStream, GUID_NULL, S_OK, static_cast<IMFMediaStream2 *>(stream)));
                MFTrace(L"Source::Start: starting stream id=%u", sid);
                CHECKHR(stream->Start(mt));
                if (mt != nullptr) mt->Release();
            }
        }
        sd->Release();
    }

    PROPVARIANT startTime;
    PropVariantInit(&startTime);
    startTime.vt = VT_I8;
    startTime.hVal.QuadPart = MFGetSystemTime();
    CHECKHR(m_spEventQueue->QueueEventParamVar(MESourceStarted, GUID_NULL, S_OK, &startTime));
    PropVariantClear(&startTime);

    m_state = SrcStarted;
    return S_OK;
}

STDMETHODIMP MyCamMediaSource::Stop() {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    if (m_state != SrcStarted) return MF_E_INVALID_STATE_TRANSITION;
    m_state = SrcStopped;

    if (m_stream != nullptr) {
        CHECKHR(m_stream->Stop(TRUE));
    }
    return m_spEventQueue->QueueEventParamVar(MESourceStopped, GUID_NULL, S_OK, nullptr);
}

// IMFMediaSourceEx
STDMETHODIMP MyCamMediaSource::GetSourceAttributes(IMFAttributes **ppAttributes) {
    if (ppAttributes == nullptr) return E_POINTER;
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    if (m_spSourceAttributes == nullptr) return E_UNEXPECTED;
    *ppAttributes = m_spSourceAttributes;
    m_spSourceAttributes->AddRef();
    return S_OK;
}

STDMETHODIMP MyCamMediaSource::GetStreamAttributes(DWORD dwStreamIdentifier, IMFAttributes **ppAttributes) {
    if (ppAttributes == nullptr) return E_POINTER;
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    MyCamMediaStream *stream = _GetStreamById(dwStreamIdentifier);
    if (stream == nullptr) return MF_E_NOT_FOUND;
    IMFAttributes *attrs = stream->StreamAttributes();
    if (attrs == nullptr) return E_UNEXPECTED;
    *ppAttributes = attrs;
    attrs->AddRef();
    return S_OK;
}

STDMETHODIMP MyCamMediaSource::SetD3DManager(IUnknown *pManager) {
    // Ignored (return code is ignored by FrameServer); we never use DX surfaces.
    UNREFERENCED_PARAMETER(pManager);
    return E_NOTIMPL;
}

// IMFGetService
STDMETHODIMP MyCamMediaSource::GetService(REFGUID guidService, REFIID riid, LPVOID *ppvObject) {
    MFTraceGuid("GetService service", guidService);
    MFTraceGuid("GetService riid", riid);
    UNREFERENCED_PARAMETER(guidService);
    UNREFERENCED_PARAMETER(riid);
    if (ppvObject != nullptr) *ppvObject = nullptr;
    return MF_E_UNSUPPORTED_SERVICE;
}

// IKsControl -- no custom controls; mimic an AVStream miniport that has not
// registered a handler for the requested operation.
STDMETHODIMP MyCamMediaSource::KsProperty(PKSPROPERTY pProperty, ULONG ulPropertyLength,
                                          LPVOID pPropertyData, ULONG ulDataLength,
                                          ULONG *pBytesReturned) {
    UNREFERENCED_PARAMETER(pProperty);
    UNREFERENCED_PARAMETER(ulPropertyLength);
    UNREFERENCED_PARAMETER(pPropertyData);
    UNREFERENCED_PARAMETER(ulDataLength);
    if (pBytesReturned != nullptr) *pBytesReturned = 0;
    return HRESULT_FROM_WIN32(ERROR_SET_NOT_FOUND);
}

STDMETHODIMP MyCamMediaSource::KsMethod(PKSMETHOD pMethod, ULONG ulMethodLength,
                                        LPVOID pMethodData, ULONG ulDataLength,
                                        ULONG *pBytesReturned) {
    UNREFERENCED_PARAMETER(pMethod);
    UNREFERENCED_PARAMETER(ulMethodLength);
    UNREFERENCED_PARAMETER(pMethodData);
    UNREFERENCED_PARAMETER(ulDataLength);
    if (pBytesReturned != nullptr) *pBytesReturned = 0;
    return HRESULT_FROM_WIN32(ERROR_SET_NOT_FOUND);
}

STDMETHODIMP MyCamMediaSource::KsEvent(PKSEVENT pEvent, ULONG ulEventLength,
                                       LPVOID pEventData, ULONG ulDataLength,
                                       ULONG *pBytesReturned) {
    UNREFERENCED_PARAMETER(pEvent);
    UNREFERENCED_PARAMETER(ulEventLength);
    UNREFERENCED_PARAMETER(pEventData);
    UNREFERENCED_PARAMETER(ulDataLength);
    if (pBytesReturned != nullptr) *pBytesReturned = 0;
    return HRESULT_FROM_WIN32(ERROR_SET_NOT_FOUND);
}

// IMFSampleAllocatorControl
STDMETHODIMP MyCamMediaSource::SetDefaultAllocator(DWORD dwOutputStreamID, IUnknown *pAllocator) {
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    MyCamMediaStream *stream = _GetStreamById(dwOutputStreamID);
    if (stream == nullptr) return MF_E_NOT_FOUND;
    MFTrace(L"SetDefaultAllocator: stream=%u allocator=%p", dwOutputStreamID, pAllocator);

    IMFVideoSampleAllocator *allocator = nullptr;
    if (pAllocator != nullptr) {
        HRESULT hr = pAllocator->QueryInterface(IID_IMFVideoSampleAllocator,
                                                reinterpret_cast<void **>(&allocator));
        if (FAILED(hr)) return hr;
    }
    CHECKHR(stream->SetSampleAllocator(allocator));
    if (allocator != nullptr) allocator->Release();
    return S_OK;
}

STDMETHODIMP MyCamMediaSource::GetAllocatorUsage(DWORD dwOutputStreamID, DWORD *pdwInputStreamID,
                                                 MFSampleAllocatorUsage *peUsage) {
    if (pdwInputStreamID == nullptr || peUsage == nullptr) return E_POINTER;
    AutoLock lock(&m_lock);
    CHECKHR(_CheckShutdown());
    if (_GetStreamById(dwOutputStreamID) == nullptr) return MF_E_NOT_FOUND;
    *pdwInputStreamID = dwOutputStreamID;
    *peUsage = MFSampleAllocatorUsage_UsesProvidedAllocator;
    return S_OK;
}

// ---------------------------------------------------------------------------
// MyCamMediaSourceActivate implementation
// ---------------------------------------------------------------------------

MyCamMediaSourceActivate::MyCamMediaSourceActivate()
    : m_ref(1), m_spAttributes(nullptr), m_pSource(nullptr) {}

MyCamMediaSourceActivate::~MyCamMediaSourceActivate() {
    if (m_pSource != nullptr) m_pSource->Release();
    if (m_spAttributes != nullptr) m_spAttributes->Release();
}

STDMETHODIMP MyCamMediaSourceActivate::QueryInterface(REFIID riid, void **ppv) {
    if (ppv == nullptr) return E_POINTER;
    *ppv = nullptr;
    if (riid == IID_IUnknown || riid == IID_IMFActivate || riid == IID_IMFAttributes) {
        *ppv = static_cast<IMFActivate *>(this);
    } else {
        return E_NOINTERFACE;
    }
    AddRef();
    return S_OK;
}

STDMETHODIMP_(ULONG) MyCamMediaSourceActivate::AddRef() {
    return static_cast<ULONG>(InterlockedIncrement(&m_ref));
}

STDMETHODIMP_(ULONG) MyCamMediaSourceActivate::Release() {
    LONG r = InterlockedDecrement(&m_ref);
    if (r == 0) delete this;
    return static_cast<ULONG>(r);
}

HRESULT MyCamMediaSourceActivate::Initialize() {
    return MFCreateAttributes(&m_spAttributes, 2);
}

STDMETHODIMP MyCamMediaSourceActivate::ActivateObject(REFIID riid, void **ppv) {
    if (ppv == nullptr) return E_POINTER;
    *ppv = nullptr;
    MFTraceGuid("ActivateObject riid", riid);

    MyCamMediaSource *pSource = new MyCamMediaSource();
    if (pSource == nullptr) return E_OUTOFMEMORY;
    HRESULT hr = pSource->Initialize(m_spAttributes);
    MFTrace(L"ActivateObject: source Initialize hr=0x%08lX", static_cast<unsigned long>(hr));
    if (FAILED(hr)) {
        pSource->Release();
        return hr;
    }

    hr = pSource->QueryInterface(riid, ppv);
    if (SUCCEEDED(hr)) {
        if (m_pSource != nullptr) m_pSource->Release();
        m_pSource = pSource;
        pSource->AddRef();
    }
    pSource->Release();
    return hr;
}

STDMETHODIMP MyCamMediaSourceActivate::ShutdownObject() {
    return S_OK;
}

STDMETHODIMP MyCamMediaSourceActivate::DetachObject() {
    if (m_pSource != nullptr) {
        m_pSource->Release();
        m_pSource = nullptr;
    }
    return S_OK;
}

// IMFAttributes forwarding
STDMETHODIMP MyCamMediaSourceActivate::GetItem(REFGUID guidKey, PROPVARIANT *pValue) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetItem(guidKey, pValue);
}
STDMETHODIMP MyCamMediaSourceActivate::GetItemType(REFGUID guidKey, MF_ATTRIBUTE_TYPE *pType) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetItemType(guidKey, pType);
}
STDMETHODIMP MyCamMediaSourceActivate::CompareItem(REFGUID guidKey, REFPROPVARIANT Value, BOOL *pbResult) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->CompareItem(guidKey, Value, pbResult);
}
STDMETHODIMP MyCamMediaSourceActivate::Compare(IMFAttributes *pTheirs, MF_ATTRIBUTES_MATCH_TYPE MatchType, BOOL *pbResult) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->Compare(pTheirs, MatchType, pbResult);
}
STDMETHODIMP MyCamMediaSourceActivate::GetUINT32(REFGUID guidKey, UINT32 *punValue) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetUINT32(guidKey, punValue);
}
STDMETHODIMP MyCamMediaSourceActivate::GetUINT64(REFGUID guidKey, UINT64 *punValue) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetUINT64(guidKey, punValue);
}
STDMETHODIMP MyCamMediaSourceActivate::GetDouble(REFGUID guidKey, double *pfValue) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetDouble(guidKey, pfValue);
}
STDMETHODIMP MyCamMediaSourceActivate::GetGUID(REFGUID guidKey, GUID *pguidValue) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetGUID(guidKey, pguidValue);
}
STDMETHODIMP MyCamMediaSourceActivate::GetStringLength(REFGUID guidKey, UINT32 *pcchLength) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetStringLength(guidKey, pcchLength);
}
STDMETHODIMP MyCamMediaSourceActivate::GetString(REFGUID guidKey, LPWSTR pwszValue, UINT32 cchBufSize, UINT32 *pcchLength) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetString(guidKey, pwszValue, cchBufSize, pcchLength);
}
STDMETHODIMP MyCamMediaSourceActivate::GetAllocatedString(REFGUID guidKey, LPWSTR *ppwszValue, UINT32 *pcchLength) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetAllocatedString(guidKey, ppwszValue, pcchLength);
}
STDMETHODIMP MyCamMediaSourceActivate::GetBlobSize(REFGUID guidKey, UINT32 *pcbBlobSize) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetBlobSize(guidKey, pcbBlobSize);
}
STDMETHODIMP MyCamMediaSourceActivate::GetBlob(REFGUID guidKey, UINT8 *pBuf, UINT32 cbBufSize, UINT32 *pcbBlobSize) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetBlob(guidKey, pBuf, cbBufSize, pcbBlobSize);
}
STDMETHODIMP MyCamMediaSourceActivate::GetAllocatedBlob(REFGUID guidKey, UINT8 **ppBuf, UINT32 *pcbSize) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetAllocatedBlob(guidKey, ppBuf, pcbSize);
}
STDMETHODIMP MyCamMediaSourceActivate::GetUnknown(REFGUID guidKey, REFIID riid, LPVOID *ppv) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetUnknown(guidKey, riid, ppv);
}
STDMETHODIMP MyCamMediaSourceActivate::SetItem(REFGUID guidKey, REFPROPVARIANT Value) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->SetItem(guidKey, Value);
}
STDMETHODIMP MyCamMediaSourceActivate::DeleteItem(REFGUID guidKey) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->DeleteItem(guidKey);
}
STDMETHODIMP MyCamMediaSourceActivate::DeleteAllItems() {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->DeleteAllItems();
}
STDMETHODIMP MyCamMediaSourceActivate::SetUINT32(REFGUID guidKey, UINT32 unValue) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->SetUINT32(guidKey, unValue);
}
STDMETHODIMP MyCamMediaSourceActivate::SetUINT64(REFGUID guidKey, UINT64 unValue) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->SetUINT64(guidKey, unValue);
}
STDMETHODIMP MyCamMediaSourceActivate::SetDouble(REFGUID guidKey, double fValue) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->SetDouble(guidKey, fValue);
}
STDMETHODIMP MyCamMediaSourceActivate::SetGUID(REFGUID guidKey, REFGUID guidValue) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->SetGUID(guidKey, guidValue);
}
STDMETHODIMP MyCamMediaSourceActivate::SetString(REFGUID guidKey, LPCWSTR wszValue) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->SetString(guidKey, wszValue);
}
STDMETHODIMP MyCamMediaSourceActivate::SetBlob(REFGUID guidKey, const UINT8 *pBuf, UINT32 cbBufSize) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->SetBlob(guidKey, pBuf, cbBufSize);
}
STDMETHODIMP MyCamMediaSourceActivate::SetUnknown(REFGUID guidKey, IUnknown *pUnknown) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->SetUnknown(guidKey, pUnknown);
}
STDMETHODIMP MyCamMediaSourceActivate::LockStore() {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->LockStore();
}
STDMETHODIMP MyCamMediaSourceActivate::UnlockStore() {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->UnlockStore();
}
STDMETHODIMP MyCamMediaSourceActivate::GetCount(UINT32 *pcItems) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetCount(pcItems);
}
STDMETHODIMP MyCamMediaSourceActivate::GetItemByIndex(UINT32 unIndex, GUID *pguidKey, PROPVARIANT *pValue) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->GetItemByIndex(unIndex, pguidKey, pValue);
}
STDMETHODIMP MyCamMediaSourceActivate::CopyAllItems(IMFAttributes *pDest) {
    if (m_spAttributes == nullptr) return E_UNEXPECTED;
    return m_spAttributes->CopyAllItems(pDest);
}

// ---------------------------------------------------------------------------
// Class factory + DLL infrastructure
// ---------------------------------------------------------------------------

static LONG g_cLock = 0;

class MyCamClassFactory : public IClassFactory {
public:
    MyCamClassFactory() : m_ref(1) { InterlockedIncrement(&g_cLock); }
    virtual ~MyCamClassFactory() { InterlockedDecrement(&g_cLock); }

    // IUnknown
    STDMETHODIMP QueryInterface(REFIID riid, void **ppv) override {
        if (ppv == nullptr) return E_POINTER;
        *ppv = nullptr;
        if (riid == IID_IUnknown || riid == IID_IClassFactory) {
            *ppv = static_cast<IClassFactory *>(this);
        } else {
            return E_NOINTERFACE;
        }
        AddRef();
        return S_OK;
    }
    STDMETHODIMP_(ULONG) AddRef() override { return static_cast<ULONG>(InterlockedIncrement(&m_ref)); }
    STDMETHODIMP_(ULONG) Release() override {
        LONG r = InterlockedDecrement(&m_ref);
        if (r == 0) delete this;
        return static_cast<ULONG>(r);
    }

    // IClassFactory
    STDMETHODIMP CreateInstance(IUnknown *pUnkOuter, REFIID riid, void **ppv) override {
        if (pUnkOuter != nullptr) return CLASS_E_NOAGGREGATION;
        if (ppv == nullptr) return E_POINTER;
        *ppv = nullptr;

        MyCamMediaSourceActivate *activate = new MyCamMediaSourceActivate();
        if (activate == nullptr) return E_OUTOFMEMORY;
        HRESULT hr = activate->Initialize();
        MFTrace(L"CreateInstance: Initialize hr=0x%08lX", static_cast<unsigned long>(hr));
        if (SUCCEEDED(hr)) hr = activate->QueryInterface(riid, ppv);
        MFTrace(L"CreateInstance: QI hr=0x%08lX", static_cast<unsigned long>(hr));
        activate->Release();
        return hr;
    }
    STDMETHODIMP LockServer(BOOL) override { return S_OK; }

private:
    LONG m_ref;
};

STDAPI DllGetClassObject(REFCLSID rclsid, REFIID riid, void **ppv) {
    if (ppv == nullptr) return E_POINTER;
    *ppv = nullptr;
    MFTrace(L"DllGetClassObject entered, tid=%u", GetCurrentThreadId());
    if (rclsid != CLSID_MyCamCameraMF) return CLASS_E_CLASSNOTAVAILABLE;

    MyCamClassFactory *factory = new MyCamClassFactory();
    if (factory == nullptr) return E_OUTOFMEMORY;
    HRESULT hr = factory->QueryInterface(riid, ppv);
    factory->Release();
    return hr;
}

STDAPI DllCanUnloadNow(void) {
    return (g_cLock == 0) ? S_OK : S_FALSE;
}

// WriteReg(TRUE) registers the CLSID; WriteReg(FALSE) removes it. The media
// source must be visible to the FrameServer pipeline, which runs as a service
// account (NT AUTHORITY\LocalService) and only reads the machine-wide hive, so
// the CLSID is written to HKLM\SOFTWARE\Classes\CLSID when the process is
// elevated. As a fallback (non-elevated regsvr32) it also writes
// HKEY_CURRENT_USER\Software\Classes\CLSID, which COM merges into HKEY_CLASSES_ROOT
// for this user and suffices for same-user in-process activation only. The
// virtual camera device itself is created at runtime by MFCreateVirtualCamera.
static HRESULT WriteReg(BOOL bRegister) {
    wchar_t clsid[40];
    if (StringFromGUID2(CLSID_MyCamCameraMF, clsid, 40) == 0) return E_FAIL;

    const wchar_t kHklmRoot[] = L"Software\\Classes\\CLSID";
    const wchar_t kHkcuRoot[] = L"Software\\Classes\\CLSID";
    wchar_t key[600];

    if (!bRegister) {
        wsprintfW(key, L"%s\\%s", kHklmRoot, clsid);
        RegDeleteTreeW(HKEY_LOCAL_MACHINE, key);
        wsprintfW(key, L"%s\\%s", kHkcuRoot, clsid);
        RegDeleteTreeW(HKEY_CURRENT_USER, key);
        return S_OK;
    }

    HMODULE hMod = nullptr;
    if (!GetModuleHandleExW(GET_MODULE_HANDLE_EX_FLAG_FROM_ADDRESS |
                                GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT,
                            reinterpret_cast<LPCWSTR>(&WriteReg), &hMod)) {
        return E_FAIL;
    }
    wchar_t dllPath[MAX_PATH];
    if (GetModuleFileNameW(hMod, dllPath, MAX_PATH) == 0) return E_FAIL;

    // Prefer the machine-wide hive (required by the FrameServer service, which
    // runs as NT AUTHORITY\LocalService and cannot see per-user classes). If a
    // non-elevated regsvr32 cannot write there, fall back to HKCU, which still
    // enables same-user in-process activation.
    HKEY root = HKEY_LOCAL_MACHINE;
    HKEY hk = nullptr;
    wsprintfW(key, L"%s\\%s", kHklmRoot, clsid);
    LONG lr = RegCreateKeyExW(root, key, 0, nullptr, 0, KEY_WRITE, nullptr, &hk, nullptr);
    if (lr != ERROR_SUCCESS) {
        root = HKEY_CURRENT_USER;
        wsprintfW(key, L"%s\\%s", kHkcuRoot, clsid);
        lr = RegCreateKeyExW(root, key, 0, nullptr, 0, KEY_WRITE, nullptr, &hk, nullptr);
    }
    if (lr != ERROR_SUCCESS) return HRESULT_FROM_WIN32(lr);

    RegSetValueExW(hk, L"FriendlyName", 0, REG_SZ,
                   reinterpret_cast<const BYTE *>(kFriendlyName),
                   static_cast<DWORD>(sizeof(wchar_t) * (wcslen(kFriendlyName) + 1)));

    HKEY hkInproc = nullptr;
    lr = RegCreateKeyExW(hk, L"InprocServer32", 0, nullptr, 0, KEY_WRITE, nullptr, &hkInproc, nullptr);
    if (lr == ERROR_SUCCESS) {
        RegSetValueExW(hkInproc, nullptr, 0, REG_SZ,
                       reinterpret_cast<const BYTE *>(dllPath),
                       static_cast<DWORD>(sizeof(wchar_t) * (wcslen(dllPath) + 1)));
        const wchar_t kModel[] = L"Both";
        RegSetValueExW(hkInproc, L"ThreadingModel", 0, REG_SZ,
                       reinterpret_cast<const BYTE *>(kModel),
                       static_cast<DWORD>(sizeof(wchar_t) * (wcslen(kModel) + 1)));
        RegCloseKey(hkInproc);
    }

    RegCloseKey(hk);

    // Mirror into HKCU when the machine-wide write succeeded, so the source is
    // also usable by non-elevated same-user processes. Tolerate failure.
    if (root == HKEY_LOCAL_MACHINE) {
        wsprintfW(key, L"%s\\%s", kHkcuRoot, clsid);
        hk = nullptr;
        if (RegCreateKeyExW(HKEY_CURRENT_USER, key, 0, nullptr, 0, KEY_WRITE,
                            nullptr, &hk, nullptr) == ERROR_SUCCESS) {
            RegCloseKey(hk);
        }
    }
    return S_OK;
}

STDAPI DllRegisterServer(void) {
    return WriteReg(TRUE);
}

STDAPI DllUnregisterServer(void) {
    return WriteReg(FALSE);
}
