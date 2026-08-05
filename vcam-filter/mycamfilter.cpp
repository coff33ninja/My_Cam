// mycamfilter.cpp -- DirectShow virtual camera capture source filter.
//
// Presents "MyCam Camera" as a video capture device. The filter reads the
// newest committed frame from the MyCamVcam named file mapping produced by
// internal/virtualcam (ring contract: vcam_ring.h) and delivers it as YUY2
// video at the ring's nominal rate.
//
// Registered per-user (HKCU\Software\Classes via HKEY_CLASSES_ROOT) so no
// elevation is required; appears under "Video capture sources" for DirectShow
// consumers (OBS win-dshow, Discord).
//
// Windows-only. Build with MSVC: see scripts/build-vcam.ps1.

#include <windows.h>
#include <streams.h>
#include <dshow.h>        // pulls <uuids.h> for the DirectShow GUID declarations
#include <vfwmsgs.h>      // E_PROP_ID_UNSUPPORTED, VFW_S_NO_MORE_ITEMS
#include <string.h>
#include <wchar.h>
#include <stdio.h>

// Temporary debug log (Phase 2a verification; removed later).
static void dbglog(const char *fmt, ...) {
    static CRITICAL_SECTION cs;
    static bool init = false;
    if (!init) { InitializeCriticalSection(&cs); init = true; }
    EnterCriticalSection(&cs);
    va_list ap; va_start(ap, fmt);
    char buf[512]; int n = _vsnprintf_s(buf, _countof(buf), _TRUNCATE, fmt, ap);
    va_end(ap);
    FILE *f = NULL;
    fopen_s(&f, "C:\\Users\\DRAGOHN\\AppData\\Local\\Temp\\opencode\\filter.log", "a");
    if (f) { if (n > 0) fwrite(buf, 1, (size_t)n, f); fputc('\n', f); fclose(f); }
    LeaveCriticalSection(&cs);
}

// Unix epoch time in milliseconds, the unit the producer writes into
// header.last_write_ms (internal/virtualcam/vcam.go).
static ULONGLONG epochMs();

// The ring contract is a C11 header; adapt it for C++.
#define _Static_assert static_assert
#include "../internal/virtualcam/vcam_ring.h"
#undef _Static_assert

// PROPSETID_PIN is the classic DirectShow pin property set and is NOT shipped
// in the modern Windows SDK headers; its canonical value is well known.
static const GUID MYCAM_PROPSETID_PIN =
    {0xA45C254E, 0xDF1C, 0x4EFD, {0x80, 0x20, 0x67, 0xD1, 0x46, 0xA8, 0x50, 0xE0}};

// MyCam Camera filter CLSID (fixed; branding TBD per SPEC 14.5).
static const CLSID CLSID_MyCamCamera =
    {0x6E0A3B2C, 0x8D41, 0x4F7A, {0x9C, 0x5B, 0x1E, 0x2F, 0x3A, 0x4B, 0x5C, 0x6D}};

static const wchar_t *kFilterName = L"MyCam Camera";

// Default geometry when the ring is not yet running (matches the receiver's
// internal/receiver/session.go default of 1280x720@30).
static const int kDefaultWidth = 1280;
static const int kDefaultHeight = 720;
static const int kDefaultFps = 30;

// Ring name, matching internal/virtualcam DefaultName. "Local\" makes the
// session-local namespace explicit.
static const wchar_t *kRingName = L"Local\\MyCamVcam";

// ---------------------------------------------------------------------------
// RingReader -- C++ consumer side of the vcam_ring.h contract.
//
// Mirrors the Go Reader in internal/virtualcam/ring.go. Reads use atomic loads
// so the producer's commit ordering guarantees hold on every Windows target.
// ---------------------------------------------------------------------------

class RingReader {
public:
    RingReader() {}
    ~RingReader() { close(); }

    bool open(const wchar_t *name = kRingName) {
        close();
        m_hMap = OpenFileMappingW(FILE_MAP_READ, FALSE, name);
        if (m_hMap == NULL) return false;
        m_view = static_cast<uint8_t *>(MapViewOfFile(m_hMap, FILE_MAP_READ, 0, 0, 0));
        if (m_view == NULL) {
            CloseHandle(m_hMap);
            m_hMap = NULL;
            return false;
        }
        const MyCamVcmHeader *h = header();
        if (h->magic != MYCAM_VCM_MAGIC || h->version != MYCAM_VCM_VERSION ||
            h->slot_count != MYCAM_VCM_SLOTS || h->frame_bytes == 0) {
            close();
            return false;
        }
        return true;
    }

    void close() {
        if (m_view != NULL) { UnmapViewOfFile(m_view); m_view = NULL; }
        if (m_hMap != NULL) { CloseHandle(m_hMap); m_hMap = NULL; }
    }

    bool valid() const { return m_view != NULL; }
    const uint8_t *view() const { return m_view; }

    uint32_t width() const     { return valid() ? header()->width : 0; }
    uint32_t height() const    { return valid() ? header()->height : 0; }
    uint32_t fps() const       { return (valid() && header()->fps) ? header()->fps : kDefaultFps; }
    uint32_t frameBytes() const{ return valid() ? header()->frame_bytes : 0; }

    uint64_t producerSeq() const {
        return valid() ? aLoad64(&header()->producer_seq) : 0;
    }

    uint64_t lastWriteMs() const {
        if (!valid()) return 0;
        return aLoad64(&header()->last_write_ms);
    }

    // Returns a pointer to the newest fully committed frame, or NULL if no
    // frame has been committed yet or the slot is mid-commit.
    const uint8_t *latest() {
        if (!valid()) return NULL;
        const MyCamVcmHeader *h = header();
        uint64_t s = aLoad64(&h->producer_seq);
        if (s == 0) return NULL;
        uint32_t i = static_cast<uint32_t>(s % h->slot_count);
        const MyCamVcmSlot *sl = MYCAM_VCM_SLOT(m_view, i);
        if (aLoad32(&sl->ready) != 1) return NULL;
        if (aLoad64(&sl->seq) != s) return NULL;
        return MYCAM_VCM_FRAME(m_view, i);
    }

private:
    static inline uint64_t aLoad64(const volatile uint64_t *p) {
        return *p;
    }
    static inline uint32_t aLoad32(const volatile uint32_t *p) {
        return *p;
    }
    const MyCamVcmHeader *header() const { return reinterpret_cast<const MyCamVcmHeader *>(m_view); }

    HANDLE m_hMap = NULL;
    uint8_t *m_view = NULL;
};

// ---------------------------------------------------------------------------
// Filter + stream pin
// ---------------------------------------------------------------------------

class CMyCamFilter;

class CMyCamStream : public CSourceStream,
                     public IAMStreamConfig,
                     public IKsPropertySet {
public:
    CMyCamStream(HRESULT *phr, CMyCamFilter *pFilter);
    virtual ~CMyCamStream() {}

    DECLARE_IUNKNOWN;

    // CSourceStream
    HRESULT GetMediaType(int iPosition, CMediaType *pMediaType) override;
    HRESULT CheckMediaType(const CMediaType *pMediaType) override;
    HRESULT DecideBufferSize(IMemAllocator *pAlloc, ALLOCATOR_PROPERTIES *pProperties) override;
    HRESULT FillBuffer(IMediaSample *pSample) override;

    // IAMStreamConfig
    STDMETHODIMP GetNumberOfCapabilities(int *piCount, int *piSize);
    STDMETHODIMP GetStreamCaps(int iIndex, AM_MEDIA_TYPE **ppmt, BYTE *pSCC);
    STDMETHODIMP SetFormat(AM_MEDIA_TYPE *pmt);
    STDMETHODIMP GetFormat(AM_MEDIA_TYPE **ppmt);

    // IKsPropertySet
    STDMETHODIMP Set(REFGUID guidPropSet, DWORD dwPropID, LPVOID pInstanceData,
                     DWORD cbInstanceData, LPVOID pPropData, DWORD cbPropData);
    STDMETHODIMP Get(REFGUID guidPropSet, DWORD dwPropID, LPVOID pInstanceData,
                     DWORD cbInstanceData, LPVOID pPropData, DWORD cbPropData,
                     DWORD *pcbReturned);
    STDMETHODIMP QuerySupported(REFGUID guidPropSet, DWORD dwPropID, DWORD *pTypeSupport);

    STDMETHODIMP NonDelegatingQueryInterface(REFIID riid, void **ppv) override;

private:
    void currentGeometry(int &w, int &h, int &fps) const;
    void maybeOpenRing();
    void fillBlack(BYTE *pData, LONG cbData);

    CMyCamFilter *m_pFilter;
    RingReader m_ring;
    ULONGLONG m_lastOpenTry;   // 0 = never tried since construction
    ULONGLONG m_lastFrameMs;   // 0 = first sample
    REFERENCE_TIME m_rtSample;
    REFERENCE_TIME m_rtFrameLen;
    uint64_t m_lastSeq;
};

class CMyCamFilter : public CSource {
public:
    CMyCamFilter(LPUNKNOWN pUnk, HRESULT *phr);
    static CUnknown *WINAPI CreateInstance(LPUNKNOWN pUnk, HRESULT *phr);
};

// Builds a YUY2 VIDEOINFOHEADER media type for the given geometry.
static void FillVideoInfo(CMediaType *pmt, int w, int h, int fps) {
    if (w <= 0 || h <= 0) { w = kDefaultWidth; h = kDefaultHeight; }
    if (fps <= 0) fps = kDefaultFps;
    pmt->SetType(&MEDIATYPE_Video);
    pmt->SetSubtype(&MEDIASUBTYPE_YUY2);
    pmt->SetFormatType(&FORMAT_VideoInfo);
    pmt->SetTemporalCompression(FALSE);
    pmt->SetSampleSize(w * 2 * h);

    VIDEOINFOHEADER *pvi = reinterpret_cast<VIDEOINFOHEADER *>(pmt->AllocFormatBuffer(sizeof(VIDEOINFOHEADER)));
    if (pvi == NULL) return;
    ZeroMemory(pvi, sizeof(VIDEOINFOHEADER));
    pvi->AvgTimePerFrame = 10000000LL / fps;
    pvi->dwBitRate = static_cast<DWORD>(static_cast<unsigned long long>(w) * 2 * h * 8 * fps);
    BITMAPINFOHEADER *bih = &pvi->bmiHeader;
    bih->biSize = sizeof(BITMAPINFOHEADER);
    bih->biWidth = w;
    bih->biHeight = h;
    bih->biPlanes = 1;
    bih->biBitCount = 16;
    bih->biCompression = MAKEFOURCC('Y', 'U', 'Y', '2');
    bih->biSizeImage = w * 2 * h;
}

CMyCamFilter::CMyCamFilter(LPUNKNOWN pUnk, HRESULT *phr)
    : CSource(NAME("MyCam Camera"), pUnk, CLSID_MyCamCamera, phr) {
    // CSourceStream's constructor registers the pin via CSource::AddPin,
    // which owns m_paStreams/m_iPins.
    CMyCamStream *pPin = new CMyCamStream(phr, this);
    if (pPin == NULL) {
        if (phr != NULL) *phr = E_OUTOFMEMORY;
    }
}

CUnknown *WINAPI CMyCamFilter::CreateInstance(LPUNKNOWN pUnk, HRESULT *phr) {
    return new CMyCamFilter(pUnk, phr);
}

CMyCamStream::CMyCamStream(HRESULT *phr, CMyCamFilter *pFilter)
    : CSourceStream(NAME("MyCam Capture Pin"), phr, pFilter, L"Capture"),
      m_pFilter(pFilter),
      m_lastOpenTry(0),
      m_lastFrameMs(0),
      m_rtSample(0),
      m_rtFrameLen(10000000LL / kDefaultFps),
      m_lastSeq(0) {
    FillVideoInfo(&m_mt, kDefaultWidth, kDefaultHeight, kDefaultFps);
    maybeOpenRing();
    int w, h, fps;
    currentGeometry(w, h, fps);
    m_rtFrameLen = 10000000LL / fps;
    dbglog("CMyCamStream ctor: w=%d h=%d fps=%d ring=%d", w, h, fps, m_ring.valid() ? 1 : 0);
}

void CMyCamStream::currentGeometry(int &w, int &h, int &fps) const {
    if (m_ring.valid() && m_ring.width() > 0 && m_ring.height() > 0) {
        w = static_cast<int>(m_ring.width());
        h = static_cast<int>(m_ring.height());
    } else {
        w = kDefaultWidth;
        h = kDefaultHeight;
    }
    fps = static_cast<int>(m_ring.fps());
}

void CMyCamStream::maybeOpenRing() {
    if (m_ring.valid()) return;
    ULONGLONG now = GetTickCount64();
    if (m_lastOpenTry != 0 && now - m_lastOpenTry < 1000) return;
    m_lastOpenTry = now;
    m_ring.open();
}

void CMyCamStream::fillBlack(BYTE *pData, LONG cbData) {
    // YUY2 black pixel: Y=0x00 Cb=0x80 Y=0x00 Cr=0x80 (see vcam_ring.h).
    LONG i = 0;
    for (; i + 3 < cbData; i += 4) {
        pData[i]     = 0x00;
        pData[i + 1] = 0x80;
        pData[i + 2] = 0x00;
        pData[i + 3] = 0x80;
    }
    for (; i < cbData; ++i) pData[i] = 0x00;
}

HRESULT CMyCamStream::GetMediaType(int iPosition, CMediaType *pMediaType) {
    if (iPosition < 0) return E_INVALIDARG;
    if (iPosition > 0) return VFW_S_NO_MORE_ITEMS;
    CheckPointer(pMediaType, E_POINTER);
    int w, h, fps;
    currentGeometry(w, h, fps);
    FillVideoInfo(pMediaType, w, h, fps);
    return S_OK;
}

// The base CSourceStream::CheckMediaType uses the 1-arg GetMediaType(CMediaType*)
// overload, which we do not override (it returns E_UNEXPECTED by default and the
// base ignores its HRESULT, leaving an empty type that never compares equal).
// Compare against our own generated type instead (source.h).
HRESULT CMyCamStream::CheckMediaType(const CMediaType *pMediaType) {
    CheckPointer(pMediaType, E_POINTER);
    CMediaType mt;
    HRESULT hr = GetMediaType(0, &mt);
    if (FAILED(hr)) return hr;
    if (mt == *pMediaType) return S_OK;
    return VFW_E_TYPE_NOT_ACCEPTED;
}

HRESULT CMyCamStream::DecideBufferSize(IMemAllocator *pAlloc, ALLOCATOR_PROPERTIES *pProperties) {
    CheckPointer(pAlloc, E_POINTER);
    CheckPointer(pProperties, E_POINTER);
    LONG cbBuffer = m_mt.GetSampleSize();
    if (cbBuffer <= 0) cbBuffer = kDefaultWidth * 2 * kDefaultHeight;
    if (pProperties->cbBuffer < static_cast<ULONG>(cbBuffer)) {
        pProperties->cbBuffer = static_cast<ULONG>(cbBuffer);
    }
    if (pProperties->cBuffers < 1) pProperties->cBuffers = 4;
    pProperties->cbAlign = 1;
    pProperties->cbPrefix = 0;

    ALLOCATOR_PROPERTIES actual;
    HRESULT hr = pAlloc->SetProperties(pProperties, &actual);
    if (FAILED(hr)) return hr;
    if (actual.cbBuffer < static_cast<ULONG>(cbBuffer)) return E_FAIL;
    return S_OK;
}

HRESULT CMyCamStream::FillBuffer(IMediaSample *pSample) {
    CheckPointer(pSample, E_POINTER);
    BYTE *pData = NULL;
    HRESULT hr = pSample->GetPointer(&pData);
    dbglog("FillBuffer: GetPointer hr=%08lx cb=%ld", (unsigned long)hr, (long)pSample->GetSize());
    if (FAILED(hr)) return hr;
    LONG cbData = pSample->GetSize();

    maybeOpenRing();
    dbglog("FillBuffer: after maybeOpenRing valid=%d view=%p", m_ring.valid() ? 1 : 0, (const void *)m_ring.view());

    // Watchdog: the producer's heartbeat is system epoch ms; deliver black
    // when the producer has not committed within 2 seconds (vcam_ring.h).
    bool producerFresh = false;
    if (m_ring.valid()) {
        uint64_t lw = m_ring.lastWriteMs();
        uint64_t now = epochMs();
        dbglog("FillBuffer: eval lw=%llu now=%llu", (unsigned long long)lw, (unsigned long long)now);
        producerFresh = lw != 0 && (now - lw) < 2000;
    }
    dbglog("FillBuffer: after producerFresh fresh=%d lw=%llu now=%llu", producerFresh ? 1 : 0, (unsigned long long)m_ring.lastWriteMs(), (unsigned long long)epochMs());

    int outFps = static_cast<int>(m_ring.fps());
    dbglog("FillBuffer: after fps=%d seq=%llu", outFps, (unsigned long long)m_ring.producerSeq());

    const uint8_t *src = producerFresh ? m_ring.latest() : NULL;
    dbglog("FillBuffer: fresh=%d valid=%d lw=%llu now=%llu src=%p", producerFresh ? 1 : 0, m_ring.valid() ? 1 : 0, (unsigned long long)m_ring.lastWriteMs(), (unsigned long long)epochMs(), (const void *)src);
    if (src != NULL) {
        uint32_t fb = m_ring.frameBytes();
        LONG n = static_cast<LONG>(fb < static_cast<uint32_t>(cbData) ? fb : static_cast<uint32_t>(cbData));
        dbglog("FillBuffer: memcpy src=%p dst=%p n=%ld", (const void *)src, (const void *)pData, (long)n);
        memcpy(pData, src, static_cast<size_t>(n));
        dbglog("FillBuffer: memcpy done");
        pSample->SetActualDataLength(n);
        if (n < cbData) {
            // Allocator gave us more room than one frame: pad with black.
            for (LONG i = n; i + 3 < cbData; i += 4) {
                pData[i]     = 0x00;
                pData[i + 1] = 0x80;
                pData[i + 2] = 0x00;
                pData[i + 3] = 0x80;
            }
        }
        m_lastSeq = m_ring.producerSeq();
    } else {
        fillBlack(pData, cbData);
        pSample->SetActualDataLength(cbData);
    }

    // Pace delivery to the nominal fps (drop-semantics: always the newest).
    ULONGLONG now = GetTickCount64();
    if (m_lastFrameMs != 0) {
        ULONGLONG intervalMs = 1000 / static_cast<ULONGLONG>(outFps);
        ULONGLONG elapsed = now - m_lastFrameMs;
        if (elapsed < intervalMs) Sleep(static_cast<DWORD>(intervalMs - elapsed));
    }
    m_lastFrameMs = GetTickCount64();

    REFERENCE_TIME rtStart = m_rtSample;
    REFERENCE_TIME rtStop = m_rtSample + m_rtFrameLen;
    pSample->SetTime(&rtStart, &rtStop);
    pSample->SetMediaTime(&rtStart, &rtStop);
    pSample->SetSyncPoint(TRUE);
    m_rtSample = rtStop;
    dbglog("FillBuffer: delivered n=%ld seq=%llu fresh=%d", (long)(producerFresh ? m_ring.frameBytes() : cbData), (unsigned long long)m_ring.producerSeq(), producerFresh ? 1 : 0);

    return S_OK;
}

STDMETHODIMP CMyCamStream::NonDelegatingQueryInterface(REFIID riid, void **ppv) {
    if (riid == IID_IAMStreamConfig) {
        return GetInterface(static_cast<IAMStreamConfig *>(this), ppv);
    }
    if (riid == IID_IKsPropertySet) {
        return GetInterface(static_cast<IKsPropertySet *>(this), ppv);
    }
    return CSourceStream::NonDelegatingQueryInterface(riid, ppv);
}

// ---- IAMStreamConfig ------------------------------------------------------

STDMETHODIMP CMyCamStream::GetNumberOfCapabilities(int *piCount, int *piSize) {
    CheckPointer(piCount, E_POINTER);
    CheckPointer(piSize, E_POINTER);
    *piCount = 1;
    *piSize = sizeof(VIDEO_STREAM_CONFIG_CAPS);
    return S_OK;
}

STDMETHODIMP CMyCamStream::GetStreamCaps(int iIndex, AM_MEDIA_TYPE **ppmt, BYTE *pSCC) {
    if (iIndex < 0) return E_INVALIDARG;
    if (iIndex > 0) return S_FALSE;
    CheckPointer(ppmt, E_POINTER);

    int w, h, fps;
    currentGeometry(w, h, fps);

    if (pSCC != NULL) {
        VIDEO_STREAM_CONFIG_CAPS *caps = reinterpret_cast<VIDEO_STREAM_CONFIG_CAPS *>(pSCC);
        ZeroMemory(caps, sizeof(VIDEO_STREAM_CONFIG_CAPS));
        caps->guid = FORMAT_VideoInfo;
        caps->VideoStandard = 0;
        caps->InputSize.cx = w;
        caps->InputSize.cy = h;
        caps->MinCroppingSize.cx = w;
        caps->MinCroppingSize.cy = h;
        caps->MaxCroppingSize.cx = w;
        caps->MaxCroppingSize.cy = h;
        caps->CropGranularityX = 1;
        caps->CropGranularityY = 1;
        caps->CropAlignX = 0;
        caps->CropAlignY = 0;
        caps->MinOutputSize.cx = w;
        caps->MinOutputSize.cy = h;
        caps->MaxOutputSize.cx = w;
        caps->MaxOutputSize.cy = h;
        caps->OutputGranularityX = 1;
        caps->OutputGranularityY = 1;
        caps->MinFrameInterval = 10000000LL / fps;
        caps->MaxFrameInterval = 10000000LL / fps;
        caps->MinBitsPerSecond = static_cast<LONGLONG>(w) * 2 * h * 8 * fps;
        caps->MaxBitsPerSecond = static_cast<LONGLONG>(w) * 2 * h * 8 * fps;
    }

    CMediaType mt;
    FillVideoInfo(&mt, w, h, fps);
    *ppmt = reinterpret_cast<AM_MEDIA_TYPE *>(CoTaskMemAlloc(sizeof(AM_MEDIA_TYPE)));
    if (*ppmt == NULL) return E_OUTOFMEMORY;
    CopyMediaType(*ppmt, &mt);
    return S_OK;
}

STDMETHODIMP CMyCamStream::SetFormat(AM_MEDIA_TYPE *pmt) {
    CheckPointer(pmt, E_POINTER);
    if (pmt->formattype != FORMAT_VideoInfo) return E_INVALIDARG;
    VIDEOINFOHEADER *pvi = reinterpret_cast<VIDEOINFOHEADER *>(pmt->pbFormat);
    if (pvi == NULL) return E_INVALIDARG;
    if (pmt->subtype != MEDIASUBTYPE_YUY2) return E_INVALIDARG;

    int w = pvi->bmiHeader.biWidth;
    int h = pvi->bmiHeader.biHeight < 0 ? -pvi->bmiHeader.biHeight : pvi->bmiHeader.biHeight;
    int cw, ch, cfps;
    currentGeometry(cw, ch, cfps);
    if (w != cw || h != ch) return E_INVALIDARG; // we cannot scale

    m_mt = *pmt; // deep copy via CMediaType::operator=
    return S_OK;
}

STDMETHODIMP CMyCamStream::GetFormat(AM_MEDIA_TYPE **ppmt) {
    CheckPointer(ppmt, E_POINTER);
    *ppmt = reinterpret_cast<AM_MEDIA_TYPE *>(CoTaskMemAlloc(sizeof(AM_MEDIA_TYPE)));
    if (*ppmt == NULL) return E_OUTOFMEMORY;
    CopyMediaType(*ppmt, &m_mt);
    return S_OK;
}

// ---- IKsPropertySet -------------------------------------------------------

STDMETHODIMP CMyCamStream::Set(REFGUID guidPropSet, DWORD dwPropID, LPVOID pInstanceData,
                               DWORD cbInstanceData, LPVOID pPropData, DWORD cbPropData) {
    UNREFERENCED_PARAMETER(guidPropSet);
    UNREFERENCED_PARAMETER(dwPropID);
    UNREFERENCED_PARAMETER(pInstanceData);
    UNREFERENCED_PARAMETER(cbInstanceData);
    UNREFERENCED_PARAMETER(pPropData);
    UNREFERENCED_PARAMETER(cbPropData);
    return E_PROP_ID_UNSUPPORTED;
}

STDMETHODIMP CMyCamStream::Get(REFGUID guidPropSet, DWORD dwPropID, LPVOID pInstanceData,
                               DWORD cbInstanceData, LPVOID pPropData, DWORD cbPropData,
                               DWORD *pcbReturned) {
    UNREFERENCED_PARAMETER(pInstanceData);
    UNREFERENCED_PARAMETER(cbInstanceData);
    if (guidPropSet != MYCAM_PROPSETID_PIN) return E_PROP_ID_UNSUPPORTED;
    if (dwPropID == AMPROPERTY_PIN_CATEGORY) {
        if (pPropData == NULL || cbPropData < sizeof(GUID)) return E_UNEXPECTED;
        if (pcbReturned != NULL) *pcbReturned = sizeof(GUID);
        *reinterpret_cast<GUID *>(pPropData) = PIN_CATEGORY_CAPTURE;
        return S_OK;
    }
    return E_PROP_ID_UNSUPPORTED;
}

STDMETHODIMP CMyCamStream::QuerySupported(REFGUID guidPropSet, DWORD dwPropID,
                                          DWORD *pTypeSupport) {
    if (guidPropSet != MYCAM_PROPSETID_PIN) return E_PROP_ID_UNSUPPORTED;
    if (dwPropID == AMPROPERTY_PIN_CATEGORY || dwPropID == AMPROPERTY_PIN_MEDIUM) {
        if (pTypeSupport != NULL) *pTypeSupport = KSPROPERTY_SUPPORT_GET;
        return S_OK;
    }
    return E_PROP_ID_UNSUPPORTED;
}

// ---- DLL infrastructure ---------------------------------------------------

CFactoryTemplate g_Templates[] = {
    {L"MyCam Camera", &CLSID_MyCamCamera, CMyCamFilter::CreateInstance, NULL, NULL}};
int g_cTemplates = 1;

// epochMs returns the current Unix epoch time in milliseconds, the unit the
// producer writes into header.last_write_ms (internal/virtualcam/vcam.go).
static ULONGLONG epochMs() {
    FILETIME ft;
    GetSystemTimeAsFileTime(&ft);
    ULARGE_INTEGER ul;
    ul.LowPart = ft.dwLowDateTime;
    ul.HighPart = ft.dwHighDateTime;
    return (ul.QuadPart - 116444736000000000ULL) / 10000ULL;
}

// WriteReg(TRUE) registers the filter CLSID and the video-capture device
// instance; WriteReg(FALSE) removes them. Registration is per-user: we write
// under HKEY_CURRENT_USER\Software\Classes\CLSID, which is the non-elevated
// store COM and DirectShow merge into HKEY_CLASSES_ROOT for this user.
static HRESULT WriteReg(BOOL bRegister) {
    wchar_t clsid[40];
    if (StringFromGUID2(CLSID_MyCamCamera, clsid, 40) == 0) return E_FAIL;

    // HKEY_CURRENT_USER\Software\Classes\CLSID
    const wchar_t kClsidRoot[] = L"Software\\Classes\\CLSID";
    const wchar_t kCategory[] = L"{860BB310-5D01-11D0-BD3B-00A0C911CE86}"; // CLSID_VideoInputDeviceCategory
    wchar_t key[600];

    if (!bRegister) {
        wsprintfW(key, L"%s\\%s\\Instance\\%s", kClsidRoot, kCategory, clsid);
        RegDeleteTreeW(HKEY_CURRENT_USER, key);
        wsprintfW(key, L"%s\\%s", kClsidRoot, clsid);
        RegDeleteTreeW(HKEY_CURRENT_USER, key);
        return S_OK;
    }

    // Resolve this DLL's own path from the address of WriteReg, so the
    // registered InprocServer32 is correct even though g_hInst is only set
    // when the DLL entry point is DllEntryPoint (we keep the CRT default).
    HMODULE hMod = NULL;
    if (!GetModuleHandleExW(GET_MODULE_HANDLE_EX_FLAG_FROM_ADDRESS |
                                GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT,
                            reinterpret_cast<LPCWSTR>(&WriteReg), &hMod)) {
        return E_FAIL;
    }
    wchar_t dllPath[MAX_PATH];
    if (GetModuleFileNameW(hMod, dllPath, MAX_PATH) == 0) return E_FAIL;

    wsprintfW(key, L"%s\\%s", kClsidRoot, clsid);
    HKEY hk = NULL;
    LONG lr = RegCreateKeyExW(HKEY_CURRENT_USER, key, 0, NULL, 0, KEY_WRITE, NULL, &hk, NULL);
    if (lr != ERROR_SUCCESS) return HRESULT_FROM_WIN32(lr);

    RegSetValueExW(hk, L"FriendlyName", 0, REG_SZ,
                   reinterpret_cast<const BYTE *>(kFilterName),
                   static_cast<DWORD>(sizeof(wchar_t) * (wcslen(kFilterName) + 1)));

    HKEY hkInproc = NULL;
    lr = RegCreateKeyExW(hk, L"InprocServer32", 0, NULL, 0, KEY_WRITE, NULL, &hkInproc, NULL);
    if (lr == ERROR_SUCCESS) {
        RegSetValueExW(hkInproc, NULL, 0, REG_SZ,
                       reinterpret_cast<const BYTE *>(dllPath),
                       static_cast<DWORD>(sizeof(wchar_t) * (wcslen(dllPath) + 1)));
        const wchar_t kModel[] = L"Both";
        RegSetValueExW(hkInproc, L"ThreadingModel", 0, REG_SZ,
                       reinterpret_cast<const BYTE *>(kModel),
                       static_cast<DWORD>(sizeof(wchar_t) * (wcslen(kModel) + 1)));
        RegCloseKey(hkInproc);
    }

    wsprintfW(key, L"%s\\%s\\Instance\\%s", kClsidRoot, kCategory, clsid);
    HKEY hkInstance = NULL;
    lr = RegCreateKeyExW(HKEY_CURRENT_USER, key, 0, NULL, 0, KEY_WRITE, NULL, &hkInstance, NULL);
    if (lr == ERROR_SUCCESS) {
        RegSetValueExW(hkInstance, L"CLSID", 0, REG_SZ,
                       reinterpret_cast<const BYTE *>(clsid),
                       static_cast<DWORD>(sizeof(wchar_t) * (wcslen(clsid) + 1)));
        RegSetValueExW(hkInstance, L"FriendlyName", 0, REG_SZ,
                       reinterpret_cast<const BYTE *>(kFilterName),
                       static_cast<DWORD>(sizeof(wchar_t) * (wcslen(kFilterName) + 1)));
        RegCloseKey(hkInstance);
    }

    RegCloseKey(hk);
    return S_OK;
}

STDAPI DllRegisterServer(void) {
    return WriteReg(TRUE);
}

STDAPI DllUnregisterServer(void) {
    return WriteReg(FALSE);
}
