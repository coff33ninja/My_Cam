// mf-smoketest.cpp -- in-process Media Foundation smoke test for the MyCam
// virtual camera custom media source (vcam-mf/mycamsource.dll).
//
// Mirrors what FrameServer does when a consumer app opens the virtual camera:
//   CoCreate the IMFActivate for our CLSID, ActivateObject -> IMFMediaSource,
//   read the source/stream attributes and media types (YUY2 1280x720@30),
//   install a video sample allocator via IMFSampleAllocatorControl, Start the
//   source, then RequestSample repeatedly and collect the MEMediaSample events
//   to prove real YUY2 frames are delivered with the right geometry.
//
// When a ring producer is running (tmp/ringwriter, started by
// scripts/verify-vcam-mf.ps1), delivered frames contain real non-black pixels;
// the harness records that as "content seen".
//
// Exit code: 0 = PASS (all checks), 1 = a check failed.
//
// Build: see scripts/verify-vcam-mf.ps1. Links mfplat.lib + mfuuid.lib.
#include <windows.h>
#include <ks.h>
#include <ksproxy.h>
#include <ksmedia.h>
#include <mfapi.h>
#include <mfidl.h>
#include <mfobjects.h>
#include <mferror.h>
#include <propvarutil.h>
#include <stdio.h>
#include <wchar.h>
#include <string.h>

#pragma comment(lib, "mfplat.lib")
#pragma comment(lib, "mfuuid.lib")
#pragma comment(lib, "ole32.lib")
#pragma comment(lib, "oleaut32.lib")

// Same CLSID as vcam-mf/mycamsource.cpp.
static const CLSID CLSID_MyCamCameraMF =
    {0xED86EA1F, 0x7950, 0x407B, {0x8C, 0x14, 0x1F, 0xE4, 0x0F, 0xD3, 0xA7, 0xC6}};

// ksproxy.h only declares IID_IKsControl when initguid.h is included (which
// would collide with mfuuid.lib), so define it here explicitly.
static const IID IID_IKsControl_Local =
    {0x28F54685, 0x06FD, 0x11D2, {0xB2, 0x7A, 0x00, 0xA0, 0xC9, 0x22, 0x31, 0x96}};

static const DWORD kRequestedFrames = 12;
static const DWORD kExpectedWidth = 1280;
static const DWORD kExpectedHeight = 720;
static const DWORD kExpectedFrameBytes = kExpectedWidth * 2 * kExpectedHeight;

static int g_failures = 0;
static volatile long g_frames = 0;
static volatile long g_bytes = 0;
static volatile long g_sawContent = 0;

static void PrintHR(const char *what, HRESULT hr) {
    printf("%-40s 0x%08X%s\n", what, (unsigned)hr, FAILED(hr) ? "  <-- FAILED" : "");
}

static void Check(const char *what, bool cond) {
    if (cond) { printf("  ok: %s\n", what); }
    else { printf("  FAIL: %s\n", what); g_failures++; }
}

// YUY2 black pixel is 00 80 00 80 (vcam_ring.h); any deviation means the frame
// carried real ring content rather than the black watchdog fallback. The
// sample's buffers are 2D; Lock() reports the correct contiguous length there.
static void InspectSample(IMFSample *pSample) {
    InterlockedIncrement(&g_frames);
    IMFMediaBuffer *pBuffer = NULL;
    if (FAILED(pSample->GetBufferByIndex(0, &pBuffer)) || pBuffer == NULL) return;

    BYTE *ptr = NULL;
    DWORD maxLen = 0, curLen = 0;
    if (SUCCEEDED(pBuffer->Lock(&ptr, &maxLen, &curLen)) && ptr != NULL) {
        InterlockedExchangeAdd(&g_bytes, (long)curLen);
        if (g_sawContent == 0) {
            static const BYTE black[4] = {0x00, 0x80, 0x00, 0x80};
            if (curLen >= 4 && memcmp(ptr, black, 4) != 0) InterlockedExchange(&g_sawContent, 1);
        }
        pBuffer->Unlock();
    }
    pBuffer->Release();
}

int main(void) {
    setvbuf(stdout, NULL, _IONBF, 0);
    CoInitializeEx(NULL, COINIT_MULTITHREADED);
    HRESULT hr = MFStartup(MF_VERSION);
    PrintHR("MFStartup", hr);
    if (FAILED(hr)) { printf("RESULT: FAIL (MFStartup)\n"); CoUninitialize(); return 1; }

    // 1. CoCreate the activate object, then activate a media source.
    IMFActivate *pActivate = NULL;
    hr = CoCreateInstance(CLSID_MyCamCameraMF, NULL, CLSCTX_INPROC_SERVER,
                          IID_IMFActivate, (void **)&pActivate);
    PrintHR("CoCreateInstance(IMFActivate)", hr);
    if (FAILED(hr)) {
        printf("RESULT: FAIL (filter not registered? run DllRegisterServer / scripts/verify-vcam-mf.ps1)\n");
        MFShutdown(); CoUninitialize(); return 1;
    }

    IMFMediaSource *pSource = NULL;
    hr = pActivate->ActivateObject(IID_IMFMediaSource, (void **)&pSource);
    PrintHR("ActivateObject(IMFMediaSource)", hr);
    Check("media source activated", SUCCEEDED(hr) && pSource != NULL);
    if (FAILED(hr)) { pActivate->Release(); MFShutdown(); CoUninitialize(); return 1; }

    // 2. FrameServer-relevant interfaces.
    IMFMediaSourceEx *pSourceEx = NULL;
    hr = pSource->QueryInterface(IID_IMFMediaSourceEx, (void **)&pSourceEx);
    PrintHR("QI(IMFMediaSourceEx)", hr);
    Check("IMFMediaSourceEx", SUCCEEDED(hr) && pSourceEx != NULL);

    IMFGetService *pGetService = NULL;
    hr = pSource->QueryInterface(IID_IMFGetService, (void **)&pGetService);
    PrintHR("QI(IMFGetService)", hr);
    Check("IMFGetService", SUCCEEDED(hr) && pGetService != NULL);

    IKsControl *pKs = NULL;
    hr = pSource->QueryInterface(IID_IKsControl_Local, (void **)&pKs);
    PrintHR("QI(IKsControl)", hr);
    Check("IKsControl", SUCCEEDED(hr) && pKs != NULL);

    IMFSampleAllocatorControl *pAllocControl = NULL;
    hr = pSource->QueryInterface(IID_IMFSampleAllocatorControl, (void **)&pAllocControl);
    PrintHR("QI(IMFSampleAllocatorControl)", hr);
    Check("IMFSampleAllocatorControl", SUCCEEDED(hr) && pAllocControl != NULL);

    // 3. Source attributes: legacy sensor profile collection must be present.
    {
        IMFAttributes *pAttrs = NULL;
        hr = pSourceEx ? pSourceEx->GetSourceAttributes(&pAttrs) : E_FAIL;
        PrintHR("GetSourceAttributes", hr);
        if (SUCCEEDED(hr) && pAttrs != NULL) {
            IUnknown *pProfile = NULL;
            hr = pAttrs->GetUnknown(MF_DEVICEMFT_SENSORPROFILE_COLLECTION, IID_IUnknown, (void **)&pProfile);
            Check("sensor profile collection present", SUCCEEDED(hr) && pProfile != NULL);
            if (pProfile != NULL) pProfile->Release();
            pAttrs->Release();
        } else {
            Check("sensor profile collection present", false);
        }
    }

    // 4. Stream attributes (FrameServer contract).
    {
        IMFAttributes *pStreamAttrs = NULL;
        hr = pSourceEx ? pSourceEx->GetStreamAttributes(0, &pStreamAttrs) : E_FAIL;
        PrintHR("GetStreamAttributes(0)", hr);
        if (SUCCEEDED(hr) && pStreamAttrs != NULL) {
            GUID category = GUID_NULL;
            UINT32 streamId = 0, shared = 0, fsType = 0;
            pStreamAttrs->GetGUID(MF_DEVICESTREAM_STREAM_CATEGORY, &category);
            pStreamAttrs->GetUINT32(MF_DEVICESTREAM_STREAM_ID, &streamId);
            pStreamAttrs->GetUINT32(MF_DEVICESTREAM_FRAMESERVER_SHARED, &shared);
            pStreamAttrs->GetUINT32(MF_DEVICESTREAM_ATTRIBUTE_FRAMESOURCE_TYPES, &fsType);
            printf("  category=%ls streamId=%u shared=%u frameSourceTypes=%u\n",
                   (category == PINNAME_VIDEO_CAPTURE) ? L"PINNAME_VIDEO_CAPTURE" : L"<other>",
                   streamId, shared, fsType);
            Check("stream category = PINNAME_VIDEO_CAPTURE", category == PINNAME_VIDEO_CAPTURE);
            Check("stream id = 0", streamId == 0);
            Check("frameserver shared = 1", shared == 1);
            pStreamAttrs->Release();
        } else {
            Check("stream attributes readable", false);
        }
    }

    // 5. Presentation descriptor + media type.
    IMFPresentationDescriptor *pPD = NULL;
    hr = pSource->CreatePresentationDescriptor(&pPD);
    PrintHR("CreatePresentationDescriptor", hr);
    IMFMediaType *pCurrentType = NULL;
    if (SUCCEEDED(hr) && pPD != NULL) {
        DWORD streamCount = 0;
        pPD->GetStreamDescriptorCount(&streamCount);
        printf("  streams=%u\n", streamCount);
        Check("one stream", streamCount == 1);

        BOOL selected = FALSE;
        IMFStreamDescriptor *pSD = NULL;
        hr = pPD->GetStreamDescriptorByIndex(0, &selected, &pSD);
        PrintHR("GetStreamDescriptorByIndex(0)", hr);
        Check("stream selected", SUCCEEDED(hr) && selected);

        if (SUCCEEDED(hr) && pSD != NULL) {
            IMFMediaTypeHandler *pMTH = NULL;
            hr = pSD->GetMediaTypeHandler(&pMTH);
            PrintHR("GetMediaTypeHandler", hr);
            if (SUCCEEDED(hr) && pMTH != NULL) {
                DWORD typeCount = 0;
                pMTH->GetMediaTypeCount(&typeCount);
                printf("  media type count=%u\n", typeCount);
                Check("media type count >= 1", typeCount >= 1);
                hr = pMTH->GetCurrentMediaType(&pCurrentType);
                PrintHR("GetCurrentMediaType", hr);
                pMTH->Release();
            }
            pSD->Release();
        }

        if (SUCCEEDED(hr) && pCurrentType != NULL) {
            GUID major = GUID_NULL, sub = GUID_NULL;
            pCurrentType->GetGUID(MF_MT_MAJOR_TYPE, &major);
            pCurrentType->GetGUID(MF_MT_SUBTYPE, &sub);
            UINT32 w = 0, h = 0, frn = 0, frd = 0;
            MFGetAttributeSize(pCurrentType, MF_MT_FRAME_SIZE, &w, &h);
            MFGetAttributeRatio(pCurrentType, MF_MT_FRAME_RATE, &frn, &frd);
            printf("  major=%ls subtype=%ls size=%ux%u fps=%u/%u\n",
                   (major == MFMediaType_Video) ? L"Video" : L"<other>",
                   (sub == MFVideoFormat_YUY2) ? L"YUY2" : L"<other>",
                   w, h, frn, frd);
            Check("major type = Video", major == MFMediaType_Video);
            Check("subtype = YUY2", sub == MFVideoFormat_YUY2);
            Check("frame size = 1280x720", w == kExpectedWidth && h == kExpectedHeight);
            Check("frame rate = 30/1", frn == 30 && frd == 1);
        }
    }
    Check("presentation descriptor usable", pPD != NULL && pCurrentType != NULL);

    // 6. Allocator usage + install our allocator (FrameServer's step).
    {
        DWORD inputId = 0;
        MFSampleAllocatorUsage usage = MFSampleAllocatorUsage_DoesNotAllocate;
        hr = pAllocControl ? pAllocControl->GetAllocatorUsage(0, &inputId, &usage) : E_FAIL;
        PrintHR("GetAllocatorUsage(0)", hr);
        Check("allocator usage = UsesProvidedAllocator", SUCCEEDED(hr) && usage == MFSampleAllocatorUsage_UsesProvidedAllocator);

        IMFVideoSampleAllocator *pAlloc = NULL;
        hr = MFCreateVideoSampleAllocatorEx(IID_IMFVideoSampleAllocator, (void **)&pAlloc);
        PrintHR("MFCreateVideoSampleAllocatorEx", hr);
        if (SUCCEEDED(hr) && pCurrentType != NULL) {
            hr = pAlloc->InitializeSampleAllocator(10, pCurrentType);
            PrintHR("InitializeSampleAllocator(10)", hr);
        }
        if (SUCCEEDED(hr)) {
            hr = pAllocControl ? pAllocControl->SetDefaultAllocator(0, pAlloc) : E_FAIL;
            PrintHR("SetDefaultAllocator(0)", hr);
            Check("allocator installed", SUCCEEDED(hr));
        } else {
            Check("allocator installed", false);
        }
        if (pAlloc != NULL) pAlloc->Release();
    }

    // 7. Start the source, then pull samples.
    PROPVARIANT pvarStart;
    PropVariantInit(&pvarStart);
    pvarStart.vt = VT_I8;
    pvarStart.hVal.QuadPart = 0;
    hr = pSource->Start(pPD, &GUID_NULL, &pvarStart);
    PrintHR("Start(pd, GUID_NULL, 0)", hr);
    Check("source started", SUCCEEDED(hr));
    PropVariantClear(&pvarStart);

    IMFMediaStream *pStream = NULL;
    if (SUCCEEDED(hr) && pSource != NULL) {
        // The stream object is delivered to clients on the source's event
        // queue as the MENewStream event value (this is how FrameServer and
        // the SourceReader discover streams; IMFStreamDescriptor has no
        // GetMediaStream in this SDK).
        for (int k = 0; k < 8 && pStream == NULL; ++k) {
            IMFMediaEvent *pEvent = NULL;
            hr = pSource->GetEvent(MF_EVENT_FLAG_NO_WAIT, &pEvent);
            if (FAILED(hr) || pEvent == NULL) break;
            MediaEventType met;
            if (SUCCEEDED(pEvent->GetType(&met)) && met == MENewStream) {
                PROPVARIANT pv;
                PropVariantInit(&pv);
                if (SUCCEEDED(pEvent->GetValue(&pv)) && pv.vt == VT_UNKNOWN && pv.punkVal != NULL) {
                    pv.punkVal->QueryInterface(IID_IMFMediaStream, (void **)&pStream);
                }
                PropVariantClear(&pv);
            }
            pEvent->Release();
        }
    }
    Check("stream obtained via MENewStream", pStream != NULL);

    if (SUCCEEDED(hr) && pStream != NULL) {
        bool allSamplesOk = true;
        for (DWORD i = 0; i < kRequestedFrames; ++i) {
            hr = pStream->RequestSample(NULL);
            if (FAILED(hr)) { printf("  RequestSample[%u] failed 0x%08X\n", i, (unsigned)hr); allSamplesOk = false; break; }

            // Delivery is synchronous in this source: the MEMediaSample event
            // is already queued. Drain the stream queue until we find it.
            bool gotSample = false;
            for (int k = 0; k < 8; ++k) {
                IMFMediaEvent *pEvent = NULL;
                hr = pStream->GetEvent(MF_EVENT_FLAG_NO_WAIT, &pEvent);
                if (FAILED(hr) || pEvent == NULL) break;
                MediaEventType met;
                if (SUCCEEDED(pEvent->GetType(&met)) && met == MEMediaSample) {
                    PROPVARIANT pv;
                    PropVariantInit(&pv);
                    if (SUCCEEDED(pEvent->GetValue(&pv)) && pv.vt == VT_UNKNOWN && pv.punkVal != NULL) {
                        IMFSample *pSample = NULL;
                        if (SUCCEEDED(pv.punkVal->QueryInterface(IID_IMFSample, (void **)&pSample)) && pSample != NULL) {
                            InspectSample(pSample);
                            gotSample = true;
                            pSample->Release();
                        }
                    }
                    PropVariantClear(&pv);
                }
                pEvent->Release();
                if (gotSample) break;
            }
            if (!gotSample) { printf("  no MEMediaSample for request[%u]\n", i); allSamplesOk = false; break; }
        }
        Check("all samples delivered", allSamplesOk);
        printf("  frames=%ld bytes=%ld content=%s\n", g_frames, g_bytes, g_sawContent ? "yes" : "no");
        Check("frame count matches requests", g_frames == (long)kRequestedFrames);
        Check("each sample is full YUY2 1280x720 (1843200 bytes)", g_frames > 0 && g_bytes == (long)kRequestedFrames * kExpectedFrameBytes);
        Check("real ring content seen (run with a producer)", g_sawContent != 0);
    }

    // 8. Negative contract probes.
    if (pKs != NULL) {
        KSPROPERTY ksp;
        memset(&ksp, 0, sizeof ksp);
        ksp.Set = GUID_NULL;   // not a set we handle
        ksp.Id = 0;
        ksp.Flags = KSPROPERTY_TYPE_GET;
        ULONG returned = 0;
        hr = pKs->KsProperty(&ksp, sizeof ksp, NULL, 0, &returned);
        PrintHR("KsProperty(unknown set)", hr);
        Check("KsProperty mimics AVStream (ERROR_SET_NOT_FOUND)", hr == HRESULT_FROM_WIN32(ERROR_SET_NOT_FOUND));
    }

    if (pGetService != NULL) {
        IUnknown *pService = NULL;
        // Our source supports no services, so any service GUID must fail.
        hr = pGetService->GetService(GUID_NULL, IID_IMFMediaSource, (void **)&pService);
        PrintHR("GetService(GUID_NULL)", hr);
        Check("GetService = MF_E_UNSUPPORTED_SERVICE", hr == MF_E_UNSUPPORTED_SERVICE);
    }

    // 9. Teardown.
    hr = pSource->Stop();
    PrintHR("Stop", hr);
    Check("source stopped", SUCCEEDED(hr));
    hr = pSource->Shutdown();
    PrintHR("Shutdown", hr);
    Check("source shutdown", SUCCEEDED(hr));

    if (pStream != NULL) pStream->Release();
    if (pAllocControl != NULL) pAllocControl->Release();
    if (pKs != NULL) pKs->Release();
    if (pGetService != NULL) pGetService->Release();
    if (pSourceEx != NULL) pSourceEx->Release();
    if (pCurrentType != NULL) pCurrentType->Release();
    if (pPD != NULL) pPD->Release();
    pSource->Release();
    pActivate->ShutdownObject();
    pActivate->Release();

    MFShutdown();
    CoUninitialize();

    if (g_failures == 0) { printf("RESULT: PASS\n"); return 0; }
    printf("RESULT: FAIL (%d)\n", g_failures);
    return 1;
}
