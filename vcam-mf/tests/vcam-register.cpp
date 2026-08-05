// vcam-mf/tests/vcam-register.cpp
//
// Registers (creates + activates) the MyCam virtual camera device through
// MFCreateVirtualCamera + IMFVirtualCamera::Start, then verifies the device is
// enumerable via MFEnumDeviceSources. System lifetime + CurrentUser access make
// the camera persist after this process exits, so real apps (Teams, browser
// webcam pickers) can open it.
//
// The source CLSID must already be registered (DllRegisterServer) so the
// FrameServer pipeline can CoCreate the source by sourceId.
//
//   vcam-register.exe            register + start + verify enumeration
//   vcam-register.exe -remove    remove the virtual camera
//   vcam-register.exe -check     verify enumeration only (no create/start)
//
// Exit code 0 == success, 1 == failure.

#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <mfapi.h>
#include <mfidl.h>
#include <mfobjects.h>
#include <mfvirtualcamera.h>

#include <stdio.h>
#include <string.h>

// Local GUIDs: no initguid.h here (it would collide with mfuuid.lib at link).
static const GUID CLSID_MyCamCameraMF =
    {0xED86EA1F, 0x7950, 0x407B, {0x8C, 0x14, 0x1F, 0xE4, 0x0F, 0xD3, 0xA7, 0xC6}};
static const GUID KSCATEGORY_VIDEO_CAMERA_Local =
    {0xE5323777, 0xF976, 0x4F5B, {0x9B, 0x55, 0xB9, 0x46, 0x99, 0xC4, 0x6E, 0x44}};

static const wchar_t *kSourceId = L"{ED86EA1F-7950-407B-8C14-1FE40FD3A7C6}";
static const wchar_t *kFriendlyName = L"MyCam Camera";

static int g_failures = 0;

static void Check(const char *what, HRESULT hr) {
    printf("  %-42s 0x%08X %s\n", what, hr, SUCCEEDED(hr) ? "" : "<-- FAILED");
    if (FAILED(hr)) g_failures++;
}

static HRESULT OpenVirtualCamera(IMFVirtualCamera **ppVcam) {
    HRESULT hr = MFCreateVirtualCamera(
        MFVirtualCameraType_SoftwareCameraSource,
        MFVirtualCameraLifetime_System,
        MFVirtualCameraAccess_CurrentUser,
        kFriendlyName,
        kSourceId,
        &KSCATEGORY_VIDEO_CAMERA_Local,
        1,
        ppVcam);
    return hr;
}

// Enumerate KSCATEGORY_VIDEO_CAMERA devices and report whether ours is present.
static HRESULT EnumerateAndCheck(BOOL *pFound) {
    *pFound = FALSE;

    IMFAttributes *attrs = NULL;
    HRESULT hr = MFCreateAttributes(&attrs, 4);
    if (SUCCEEDED(hr)) hr = attrs->SetGUID(MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE,
                                           MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_GUID);
    if (SUCCEEDED(hr)) hr = attrs->SetGUID(MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_CATEGORY,
                                           KSCATEGORY_VIDEO_CAMERA_Local);
    if (FAILED(hr)) { if (attrs) attrs->Release(); return hr; }

    IMFActivate **pDevices = NULL;
    UINT32 count = 0;
    hr = MFEnumDeviceSources(attrs, &pDevices, &count);
    attrs->Release();
    if (FAILED(hr)) return hr;

    printf("  devices in KSCATEGORY_VIDEO_CAMERA: %u\n", count);
    for (UINT32 i = 0; i < count; i++) {
        LPWSTR friendly = NULL;
        LPWSTR symlink = NULL;
        UINT32 len = 0;
        if (FAILED(pDevices[i]->GetAllocatedString(MF_DEVSOURCE_ATTRIBUTE_FRIENDLY_NAME, &friendly, &len))) friendly = NULL;
        len = 0;
        if (FAILED(pDevices[i]->GetAllocatedString(MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_SYMBOLIC_LINK, &symlink, &len))) symlink = NULL;
        if (friendly) {
            wprintf(L"    [%u] %s\n", i, friendly);
            if (wcsstr(friendly, L"MyCam") != NULL) *pFound = TRUE;
        } else if (symlink) {
            wprintf(L"    [%u] %s\n", i, symlink);
            if (wcsstr(symlink, L"MyCam") != NULL) *pFound = TRUE;
        }
        CoTaskMemFree(friendly);
        CoTaskMemFree(symlink);
        pDevices[i]->Release();
    }
    CoTaskMemFree(pDevices);
    return hr;
}

int wmain(int argc, wchar_t **argv) {
    BOOL removeMode = FALSE, checkMode = FALSE;
    for (int i = 1; i < argc; i++) {
        if (wcscmp(argv[i], L"-remove") == 0) removeMode = TRUE;
        else if (wcscmp(argv[i], L"-check") == 0) checkMode = TRUE;
    }

    HRESULT hr = CoInitializeEx(NULL, COINIT_MULTITHREADED);
    Check("CoInitializeEx", hr);
    if (SUCCEEDED(hr)) {
        hr = MFStartup(MF_VERSION);
        Check("MFStartup", hr);
        if (FAILED(hr)) return (g_failures ? 1 : 0);
    } else {
        return 1;
    }

    if (removeMode) {
        IMFVirtualCamera *vcam = NULL;
        hr = OpenVirtualCamera(&vcam);
        Check("MFCreateVirtualCamera (open existing)", hr);
        if (SUCCEEDED(hr)) {
            hr = vcam->Remove();
            Check("Remove()", hr);
            vcam->Release();
        }
    } else if (checkMode) {
        BOOL found = FALSE;
        hr = EnumerateAndCheck(&found);
        Check("MFEnumDeviceSources", hr);
        printf("  %s\n", found ? "ok: MyCam virtual camera is enumerable"
                               : "FAIL: MyCam virtual camera NOT found");
        if (!found) g_failures++;
    } else {
        IMFVirtualCamera *vcam = NULL;
        hr = OpenVirtualCamera(&vcam);
        Check("MFCreateVirtualCamera", hr);
        if (SUCCEEDED(hr)) {
            hr = vcam->Start(NULL);
            Check("Start()", hr);
            vcam->Release();
        }

        BOOL found = FALSE;
        hr = EnumerateAndCheck(&found);
        Check("MFEnumDeviceSources", hr);
        printf("  %s\n", found ? "ok: MyCam virtual camera is enumerable"
                               : "FAIL: MyCam virtual camera NOT found");
        if (!found) g_failures++;
    }

    MFShutdown();
    CoUninitialize();

    printf("%s (failures=%d)\n", g_failures ? "RESULT: FAIL" : "RESULT: PASS", g_failures);
    return g_failures ? 1 : 0;
}
