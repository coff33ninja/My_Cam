// smoketest.cpp -- end-to-end DirectShow smoke test for the MyCam virtual
// camera filter (vcam-filter/). Creates the filter, checks its pins and media
// types, proves it can connect (NullRenderer), then builds a graph to a
// minimal counting renderer and runs it for 3s to prove that FillBuffer
// physically delivers YUY2 1280x720 frames.
//
// When a ring producer is running (tmp/ringwriter, or the real producer via
// internal/virtualcam), the delivered frames contain real, non-black pixels;
// the harness records that as "content seen". Run it through
// scripts/verify-vcam.ps1, which starts the producer for you.
//
// Exit code: 0 = PASS (all checks), 1 = a check failed.
//
// Build: see scripts/verify-vcam.ps1. Links the vendored DirectShow base
// classes (vcam-filter/strmbase.lib).
#include <windows.h>
#include <dshow.h>
#include <streams.h>
#include <stdio.h>
#include <wchar.h>
#include <string.h>

#pragma comment(lib, "strmiids.lib")
#pragma comment(lib, "ole32.lib")
#pragma comment(lib, "oleaut32.lib")
#pragma comment(lib, "winmm.lib")
#pragma comment(lib, "user32.lib")

// Same CLSID as vcam-filter/mycamfilter.cpp.
static const CLSID CLSID_MyCamCamera =
    {0x6E0A3B2C, 0x8D41, 0x4F7A, {0x9C,0x5B,0x1E,0x2F,0x3A,0x4B,0x5C,0x6D}};

// qedit.h was removed from modern SDKs; define the GUIDs manually.
static const CLSID CLSID_NullRenderer =
    {0xC1F400A4,0x3F08,0x11D3,{0x9F,0x0B,0x00,0x60,0x08,0x03,0x9E,0x37}};
static const IID IID_ISampleGrabberCB =
    {0x0579154A,0x2B53,0x4994,{0xB0,0xD0,0xE7,0x73,0x14,0x8E,0xFF,0x85}};
static const IID IID_ISampleGrabber =
    {0x6B652FFF,0x11FE,0x4FCE,{0x92,0xAD,0x02,0x66,0xB5,0xD7,0xC7,0x8F}};
static const CLSID CLSID_SampleGrabber =
    {0xC1F400A0,0x3F08,0x11D3,{0x9F,0x0B,0x00,0x60,0x08,0x03,0x9E,0x37}};

static int g_failures = 0;

static void PrintHR(const char *what, HRESULT hr) {
    printf("%-34s 0x%08X%s\n", what, (unsigned)hr, FAILED(hr) ? "  <-- FAILED" : "");
}

// Record a boolean check. cond==true is a pass.
static void Check(const char *what, bool cond) {
    if (cond) { printf("  ok: %s\n", what); }
    else { printf("  FAIL: %s\n", what); g_failures++; }
}

// Minimal push-stream renderer built on the base classes (strmbase.lib):
// accepts any video type and counts every received sample. Ground truth that
// frames physically arrive downstream of our filter. Also records whether any
// delivered sample's first pixels are non-black (i.e. real ring content, not
// the black watchdog fallback).
static const CLSID CLSID_CounterRenderer =
    {0x7A0E3B2C, 0x8D41, 0x4F7A, {0x9C,0x5B,0x1E,0x2F,0x3A,0x4B,0x5C,0x6D}};

class CounterRenderer : public CBaseRenderer {
public:
    volatile long frames;
    volatile long bytes;
    volatile long sawContent;
    static CUnknown *WINAPI CreateInstance(LPUNKNOWN pUnk, HRESULT *phr) {
        return new CounterRenderer(pUnk, phr);
    }
    CounterRenderer(LPUNKNOWN pUnk, HRESULT *phr)
        : CBaseRenderer(CLSID_CounterRenderer, NAME("CounterRenderer"), pUnk, phr),
          frames(0), bytes(0), sawContent(0) {}
    HRESULT CheckMediaType(const CMediaType *pmt) override {
        return (pmt->majortype == MEDIATYPE_Video) ? S_OK : VFW_E_TYPE_NOT_ACCEPTED;
    }
    HRESULT DoRenderSample(IMediaSample *pSample) override {
        InterlockedIncrement(&frames);
        InterlockedExchangeAdd(&bytes, (long)pSample->GetActualDataLength());
        if (sawContent == 0) {
            BYTE *pb = NULL;
            if (SUCCEEDED(pSample->GetPointer(&pb)) && pb != NULL) {
                // YUY2 black pixel is 00 80 00 80 (vcam_ring.h).
                static const BYTE black[4] = {0x00, 0x80, 0x00, 0x80};
                if (memcmp(pb, black, 4) != 0) InterlockedExchange(&sawContent, 1);
            }
        }
        return S_OK;
    }
};

// Find the first pin of the given direction on a filter.
static IPin *FindPin(IBaseFilter *pFilter, PIN_DIRECTION dir) {
    IEnumPins *pEnum = NULL;
    IPin *pPin = NULL;
    if (FAILED(pFilter->EnumPins(&pEnum))) return NULL;
    while (pEnum->Next(1, &pPin, NULL) == S_OK && pPin != NULL) {
        PIN_DIRECTION d;
        if (SUCCEEDED(pPin->QueryDirection(&d)) && d == dir) break;
        pPin->Release(); pPin = NULL;
    }
    pEnum->Release();
    return pPin;
}

int main(void) {
    setvbuf(stdout, NULL, _IONBF, 0);
    CoInitializeEx(NULL, COINIT_APARTMENTTHREADED);

    // 1. Create the filter.
    IBaseFilter *pFilter = NULL;
    HRESULT hr = CoCreateInstance(CLSID_MyCamCamera, NULL, CLSCTX_INPROC_SERVER,
                                  IID_IBaseFilter, (void **)&pFilter);
    PrintHR("CoCreateInstance filter", hr);
    if (FAILED(hr)) { printf("RESULT: FAIL (filter not registered? run regsvr32 build\\mycamfilter.ax)\n"); CoUninitialize(); return 1; }

    GUID clsid;
    hr = pFilter->GetClassID(&clsid);
    PrintHR("GetClassID", hr);
    Check("GetClassID matches", SUCCEEDED(hr) && clsid == CLSID_MyCamCamera);

    // 2. Output pin + IAMStreamConfig capabilities.
    IPin *pOut = FindPin(pFilter, PINDIR_OUTPUT);
    Check("output pin found", pOut != NULL);
    bool capOk = false;
    if (pOut) {
        PIN_INFO info;
        if (SUCCEEDED(pOut->QueryPinInfo(&info))) {
            printf("  pin: dir=%d name=%ls\n", (int)info.dir,
                   info.achName[0] ? info.achName : L"(anon)");
            if (info.pFilter) info.pFilter->Release();
        }
        IAMStreamConfig *pSC = NULL;
        hr = pOut->QueryInterface(IID_IAMStreamConfig, (void **)&pSC);
        PrintHR("QI(IAMStreamConfig)", hr);
        if (SUCCEEDED(hr) && pSC != NULL) {
            int count = 0, size = 0;
            pSC->GetNumberOfCapabilities(&count, &size);
            printf("  caps=%d size=%d\n", count, size);
            for (int i = 0; i < count; i++) {
                AM_MEDIA_TYPE *pmt = NULL;
                BYTE *pscc = new BYTE[size];
                hr = pSC->GetStreamCaps(i, &pmt, pscc);
                if (SUCCEEDED(hr) && pmt != NULL) {
                    VIDEOINFOHEADER *pvi =
                        (VIDEOINFOHEADER *)(pmt->pbFormat ? pmt->pbFormat : NULL);
                    printf("  caps[%d] sub=%08X w=%ld h=%ld fps=%g sample=%lu\n",
                           i, (unsigned)pmt->subtype.Data1,
                           pvi ? pvi->bmiHeader.biWidth : -1,
                           pvi ? pvi->bmiHeader.biHeight : -1,
                           pvi ? 1.0e7 / (double)pvi->AvgTimePerFrame : 0.0,
                           (unsigned long)pmt->lSampleSize);
                    capOk = pmt->subtype.Data1 == 0x32595559 && // 'YUY2'
                            pvi && pvi->bmiHeader.biWidth == 1280 &&
                            pvi->bmiHeader.biHeight == 720 &&
                            pmt->lSampleSize == 1280 * 2 * 720;
                    if (pmt->pbFormat) CoTaskMemFree(pmt->pbFormat);
                    CoTaskMemFree(pmt);
                }
                delete[] pscc;
            }
            pSC->Release();
        }
        pOut->Release();
    }
    Check("caps: YUY2 1280x720@30 sample=1843200", capOk);

    // 3. Connect filter -> NullRenderer (accepts any type).
    {
        IBaseFilter *pNull = NULL;
        hr = CoCreateInstance(CLSID_NullRenderer, NULL, CLSCTX_INPROC_SERVER,
                              IID_IBaseFilter, (void **)&pNull);
        PrintHR("CoCreateInstance NullRenderer", hr);
        bool connected = false;
        if (SUCCEEDED(hr)) {
            IPin *pOut2 = FindPin(pFilter, PINDIR_OUTPUT);
            IPin *pIn = FindPin(pNull, PINDIR_INPUT);
            if (pOut2 && pIn) {
                hr = pOut2->Connect(pIn, NULL);
                PrintHR("Connect(filter->NullRenderer)", hr);
                connected = SUCCEEDED(hr);
                pOut2->Disconnect();
                pIn->Disconnect();
            }
            if (pOut2) pOut2->Release();
            if (pIn) pIn->Release();
            pNull->Release();
        }
        Check("connects to NullRenderer", connected);
    }

    // 4. Frame-flow: filter -> CounterRenderer, run 3s, count samples.
    IGraphBuilder *pGraph = NULL;
    hr = CoCreateInstance(CLSID_FilterGraph, NULL, CLSCTX_INPROC_SERVER,
                          IID_IGraphBuilder, (void **)&pGraph);
    PrintHR("CoCreateInstance FilterGraph", hr);
    CounterRenderer *pCounter = NULL;
    bool ranOk = false, stateRunning = false;
    if (SUCCEEDED(hr)) {
        hr = pGraph->AddFilter(pFilter, L"MyCam Camera");
        PrintHR("AddFilter", hr);
        HRESULT phr2 = S_OK;
        pCounter = new CounterRenderer(NULL, &phr2);
        Check("CounterRenderer created", pCounter != NULL);
        if (pCounter) pGraph->AddFilter(pCounter, L"Counter Renderer");

        IPin *pOut3 = FindPin(pFilter, PINDIR_OUTPUT);
        IPin *pRIn = pCounter ? FindPin(pCounter, PINDIR_INPUT) : NULL;
        if (pOut3 && pRIn) {
            hr = pGraph->ConnectDirect(pOut3, pRIn, NULL);
            PrintHR("ConnectDirect(filter->CounterRenderer)", hr);
        }
        if (pOut3) pOut3->Release();
        if (pRIn) pRIn->Release();

        IMediaControl *pMC = NULL;
        hr = pGraph->QueryInterface(IID_IMediaControl, (void **)&pMC);
        PrintHR("QI(IMediaControl)", hr);
        if (SUCCEEDED(hr) && pMC != NULL) {
            hr = pMC->Run();
            PrintHR("Run", hr);
            ranOk = SUCCEEDED(hr);
            for (int i = 1; i <= 6; ++i) {
                Sleep(500);
                if (pCounter)
                    printf("  t=%3dms  frames=%ld bytes=%ld%s\n", i * 500,
                           pCounter->frames, pCounter->bytes,
                           pCounter->sawContent ? "  content=yes" : "");
            }
            OAFilterState st;
            hr = pMC->GetState(500, &st);
            printf("  graph state after 3s = %d (2=running)\n", (int)st);
            stateRunning = (st == State_Running);
            pMC->Stop();
            pMC->Release();
        }
        pGraph->Release();
    }

    Check("graph ran", ranOk);
    Check("state running after 3s", stateRunning);
    Check("frames delivered > 0", pCounter != NULL && pCounter->frames > 0);
    Check("frames delivered >= 75 (approx 30fps x 3s)", pCounter != NULL && pCounter->frames >= 75);
    if (pCounter)
        printf("  total frames=%ld bytes=%ld content=%s\n",
               pCounter->frames, pCounter->bytes, pCounter->sawContent ? "yes" : "no");
    Check("real ring content seen (run with a producer)", pCounter != NULL && pCounter->sawContent);

    pFilter->Release();
    CoUninitialize();
    if (g_failures == 0) { printf("RESULT: PASS\n"); return 0; }
    printf("RESULT: FAIL (%d)\n", g_failures);
    return 1;
}
