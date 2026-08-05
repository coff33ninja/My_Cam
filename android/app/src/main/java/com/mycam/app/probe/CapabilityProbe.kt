package com.mycam.app.probe

import android.content.Context
import android.graphics.ImageFormat
import android.hardware.camera2.CameraCharacteristics
import android.hardware.camera2.CameraManager
import android.media.MediaCodecInfo
import android.media.MediaCodecList
import android.os.Build
import android.util.Log
import android.util.Size
import com.mycam.app.control.CameraInfo
import com.mycam.app.control.CapabilityReport
import com.mycam.app.control.DeviceInfo
import com.mycam.app.control.Facing

/**
 * Enumerates device + camera capability from Camera2 characteristics and
 * MediaCodec — never marketing specs (docs/SPEC.md §7.1) — and builds the
 * capability_report the phone sends once the control channel opens.
 */
object CapabilityProbe {
    private const val TAG = "CapabilityProbe"

    /** Standard resolution ladder, high -> low, filtered to what the camera supports. */
    private val standardLadder = listOf(
        Size(3840, 2160),
        Size(2560, 1440),
        Size(1920, 1080),
        Size(1280, 720),
        Size(960, 540),
        Size(640, 480),
        Size(320, 240),
    )

    fun probe(context: Context): CapabilityReport {
        val device = DeviceInfo(
            manufacturer = Build.MANUFACTURER,
            model = Build.MODEL,
            android = Build.VERSION.RELEASE,
            fingerprint = Build.FINGERPRINT,
        )
        val encoders = detectEncoders()
        val cameras = mutableListOf<CameraInfo>()
        try {
            val cm = context.getSystemService(Context.CAMERA_SERVICE) as CameraManager
            for (id in cm.cameraIdList) {
                val chars = cm.getCameraCharacteristics(id)
                cameras.add(probeCamera(id, chars, encoders))
            }
        } catch (t: Throwable) {
            Log.w(TAG, "camera enumeration failed: ${t.message}")
        }
        return CapabilityReport(device, cameras)
    }

    private fun probeCamera(id: String, chars: CameraCharacteristics, encoders: List<String>): CameraInfo {
        val facing = when (chars.get(CameraCharacteristics.LENS_FACING)) {
            CameraCharacteristics.LENS_FACING_FRONT -> Facing.FRONT
            CameraCharacteristics.LENS_FACING_EXTERNAL -> Facing.EXTERNAL
            else -> Facing.REAR
        }
        val map = chars.get(CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP)
        val sizes = mutableListOf<IntArray>()
        if (map != null) {
            val available = map.getOutputSizes(ImageFormat.YUV_420_888)?.toSet() ?: emptySet()
            for (s in standardLadder) {
                if (s in available) {
                    val fps = maxFps(map, s)
                    sizes.add(intArrayOf(s.width, s.height, fps))
                }
            }
            // Include one non-standard fallback (e.g. 1280x960) so the ladder
            // is never empty on odd sensors.
            if (sizes.isEmpty()) {
                val any = available.firstOrNull()
                if (any != null) sizes.add(intArrayOf(any.width, any.height, maxFps(map, any)))
            }
        }
        val hardwareLevel = when (chars.get(CameraCharacteristics.INFO_SUPPORTED_HARDWARE_LEVEL)) {
            CameraCharacteristics.INFO_SUPPORTED_HARDWARE_LEVEL_3 -> "level_3"
            CameraCharacteristics.INFO_SUPPORTED_HARDWARE_LEVEL_FULL -> "full"
            CameraCharacteristics.INFO_SUPPORTED_HARDWARE_LEVEL_LIMITED -> "limited"
            CameraCharacteristics.INFO_SUPPORTED_HARDWARE_LEVEL_LEGACY -> "legacy"
            CameraCharacteristics.INFO_SUPPORTED_HARDWARE_LEVEL_EXTERNAL -> "external"
            else -> "unknown"
        }
        val capabilities = (chars.get(CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES) ?: intArrayOf())
            .map(::capabilityName)
            .filterNotNull()
        return CameraInfo(
            id = id,
            facing = facing,
            sizes = sizes,
            encoders = encoders,
            hardwareLevel = hardwareLevel,
            capabilities = capabilities,
            quirks = emptyList(),
        )
    }

    private fun maxFps(map: android.hardware.camera2.params.StreamConfigurationMap, size: Size): Int {
        return try {
            val dur = map.getOutputMinFrameDuration(ImageFormat.YUV_420_888, size)
            if (dur <= 0) 30 else (1_000_000_000.0 / dur).toInt().coerceIn(1, 120)
        } catch (t: Throwable) {
            30
        }
    }

    private fun capabilityName(value: Int): String? = when (value) {
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_BACKWARD_COMPATIBLE -> "backward_compatible"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_MANUAL_SENSOR -> "manual_sensor"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_MANUAL_POST_PROCESSING -> "manual_post_processing"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_RAW -> "raw"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_PRIVATE_REPROCESSING -> "private_reprocessing"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_READ_SENSOR_SETTINGS -> "read_sensor_settings"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_BURST_CAPTURE -> "burst_capture"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_YUV_REPROCESSING -> "yuv_reprocessing"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_DEPTH_OUTPUT -> "depth_output"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_CONSTRAINED_HIGH_SPEED_VIDEO -> "constrained_high_speed_video"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_MOTION_TRACKING -> "motion_tracking"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_LOGICAL_MULTI_CAMERA -> "logical_multi_camera"
        CameraCharacteristics.REQUEST_AVAILABLE_CAPABILITIES_MONOCHROME -> "monochrome"
        else -> null
    }

    /** Hardware/software video encoders available (H.264 required, H.265 bonus). */
    private fun detectEncoders(): List<String> {
        val found = linkedSetOf<String>()
        try {
            val codecs = MediaCodecList(MediaCodecList.REGULAR_CODECS)
            for (info in codecs.codecInfos) {
                if (!info.isEncoder) continue
                val hw = Build.VERSION.SDK_INT >= 29 && info.isHardwareAccelerated
                for (type in info.supportedTypes) {
                    when {
                        type.equals("video/avc", true) && hw -> found.add("h264")
                        type.equals("video/hevc", true) && hw -> found.add("h265")
                        type.equals("video/avc", true) -> found.add("h264") // software fallback
                    }
                }
            }
        } catch (t: Throwable) {
            Log.w(TAG, "codec enumeration failed: ${t.message}")
        }
        // Order matters for the PC: h264 first.
        return found.toList()
    }
}
