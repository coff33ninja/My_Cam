// vcam-filter/tests/ds-check.cpp
//
// OBS-style DirectShow video-capture-device enumeration check. Mirrors what the
// OBS win-dshow plugin does when building its device list:
//   1. CoCreateInstance(CLSID_SystemDeviceEnum) and enumerate the video input
//      device category (CLSID_VideoInputDeviceCategory) via ICreateDevEnum.
//   2. Read each device's FriendlyName from its IPropertyBag.
//   3. For the MyCam device, bind the moniker to an IBaseFilter and query the
//      output pin's IAMStreamConfig -- the interface OBS uses to list
//      supported resolutions/bitrates -- and report the media-type count.
//
// This validates the machine-wide (HKLM) + per-user (HKCU) registration that
// the installer writes, exactly as a DirectShow consumer (OBS, Discord) sees
// it. Run it after installing; the ring producer does not need to be running.
//
//   ds-check.exe            enumerate + verify MyCam Camera opens as a capture
//                           device with an IAMStreamConfig pin
//
// Exit code 0 == success, 1 == failure.

#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <dshow.h>        // CLSID_SystemDeviceEnum, CLSID_VideoInputDeviceCategory
#include <oaidl.h>        // IPropertyBag, VARIANT

#include <stdio.h>
#include <wchar.h>

static int g_failures = 0;

static void Check(const char *what, HRESULT hr) {
    printf("  %-46s 0x%08X %s\n", what, hr, SUCCEEDED(hr) ? "" : "<-- FAILED");
    if (FAILED(hr)) g_failures++;
}

// Verify the pin exposing IAMStreamConfig exists (the capture surface OBS uses)
// and report how many media types it advertises.
static void CheckStreamConfig(IBaseFilter *pFilter) {
    IEnumPins *pPins = NULL;
    HRESULT hr = pFilter->EnumPins(&pPins);
    Check("EnumPins", hr);
    if (FAILED(hr)) return;

    IPin *pPin = NULL;
    ULONG fetched = 0;
    BOOL found = FALSE;
    while (pPins->Next(1, &pPin, &fetched) == S_OK) {
        IAMStreamConfig *pCfg = NULL;
        if (SUCCEEDED(pPin->QueryInterface(IID_IAMStreamConfig, (void **)&pCfg))) {
            found = TRUE;
            Check("pin IAMStreamConfig", S_OK);
            int count = 0, size = 0;
            HRESULT h2 = pCfg->GetNumberOfCapabilities(&count, &size);
            printf("  GetNumberOfCapabilities -> %d media type(s)\n", count);
            if (FAILED(h2)) g_failures++;
            pCfg->Release();
            pPin->Release();
            break;
        }
        pPin->Release();
        fetched = 0;
    }
    pPins->Release();
    if (!found) Check("pin IAMStreamConfig", E_NOINTERFACE);
}

int wmain(int argc, wchar_t **argv) {
    (void)argc;
    (void)argv;

    HRESULT hr = CoInitializeEx(NULL, COINIT_MULTITHREADED);
    Check("CoInitializeEx", hr);
    if (FAILED(hr)) {
        printf("RESULT: FAIL (failures=%d)\n", g_failures);
        return 1;
    }

    ICreateDevEnum *pDevEnum = NULL;
    hr = CoCreateInstance(CLSID_SystemDeviceEnum, NULL, CLSCTX_INPROC_SERVER,
                          IID_ICreateDevEnum, (void **)&pDevEnum);
    Check("CoCreateInstance(CLSID_SystemDeviceEnum)", hr);

    IEnumMoniker *pEnum = NULL;
    if (SUCCEEDED(hr))
        hr = pDevEnum->CreateClassEnumerator(CLSID_VideoInputDeviceCategory,
                                             &pEnum, 0);
    Check("CreateClassEnumerator(CLSID_VideoInputDeviceCategory)", hr);
    if (pDevEnum) pDevEnum->Release();

    BOOL found = FALSE;
    IBaseFilter *pMyCam = NULL;
    if (SUCCEEDED(hr)) {
        IMoniker *pMoniker = NULL;
        ULONG fetched = 0;
        int idx = 0;
        printf("  devices in CLSID_VideoInputDeviceCategory:\n");
        while (pEnum->Next(1, &pMoniker, &fetched) == S_OK) {
            wchar_t name[MAX_PATH] = L"";
            IPropertyBag *pBag = NULL;
            if (SUCCEEDED(pMoniker->BindToStorage(0, 0, IID_IPropertyBag,
                                                  (void **)&pBag))) {
                VARIANT var;
                VariantInit(&var);
                if (SUCCEEDED(pBag->Read(L"FriendlyName", &var, NULL)) &&
                    var.vt == VT_BSTR && var.bstrVal) {
                    wcsncpy_s(name, MAX_PATH, var.bstrVal, _TRUNCATE);
                }
                VariantClear(&var);
                pBag->Release();
            }
            wprintf(L"    [%d] %s\n", idx, name[0] ? name : L"<unnamed>");
            if (wcsstr(name, L"MyCam") != NULL) {
                found = TRUE;
                hr = pMoniker->BindToObject(0, 0, IID_IBaseFilter,
                                            (void **)&pMyCam);
                Check("BindToObject(IBaseFilter) for MyCam", hr);
            }
            pMoniker->Release();
            fetched = 0;
            idx++;
        }
        pEnum->Release();
    }

    if (found && pMyCam) {
        CheckStreamConfig(pMyCam);
        pMyCam->Release();
    }

    CoUninitialize();

    printf("  %s\n", found
                         ? "ok: MyCam Camera enumerated as a DirectShow capture device"
                         : "FAIL: MyCam Camera NOT found in video capture devices");
    if (!found) g_failures++;

    printf("%s (failures=%d)\n", g_failures ? "RESULT: FAIL" : "RESULT: PASS",
           g_failures);
    return g_failures ? 1 : 0;
}
