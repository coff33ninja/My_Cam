package com.mycam.app.transport

import android.util.Log
import org.webrtc.EglBase
import org.webrtc.HardwareVideoEncoderFactory
import org.webrtc.SoftwareVideoEncoderFactory
import org.webrtc.VideoCodecInfo
import org.webrtc.VideoEncoder
import org.webrtc.VideoEncoderFactory
import org.webrtc.VideoEncoderFallback

/**
 * Drop-in replacement for [org.webrtc.DefaultVideoEncoderFactory] that logs
 * which underlying encoder WebRTC actually gets for each codec.
 *
 * The stock factory builds (hardware, software = OpenH264) and returns a
 * VideoEncoderFallback(software, hardware) when both exist. When libwebrtc's
 * hardware allowlist does not recognize the device's H.264 MediaCodec encoder
 * (a real failure mode on some devices), createEncoder returns only the
 * OpenH264 software encoder — a CPU encoder that manages ~3fps at 1080p.
 *
 * This wrapper mirrors the stock factory exactly but logs the concrete encoder
 * classes per codec so the on-device encode path is visible in logcat. If the
 * log shows hardware=null for H264, the fix is a hardware path that bypasses
 * the allowlist (or a direct MediaCodec encoder), not the copy path.
 */
class LoggingVideoEncoderFactory(
    eglContext: EglBase.Context,
    enableIntelVp8Encoder: Boolean,
    enableH264HighProfile: Boolean,
) : VideoEncoderFactory {

    private val hardware = HardwareVideoEncoderFactory(eglContext, enableIntelVp8Encoder, enableH264HighProfile)
    private val software = SoftwareVideoEncoderFactory()

    override fun getSupportedCodecs(): Array<VideoCodecInfo> =
        (hardware.supportedCodecs + software.supportedCodecs).distinctBy { it.name }.toTypedArray()

    override fun createEncoder(info: VideoCodecInfo): VideoEncoder? {
        val hwEncoder = hardware.createEncoder(info)
        val swEncoder = software.createEncoder(info)
        Log.i(
            TAG,
            "createEncoder ${info.name}: hardware=${hwEncoder?.javaClass?.simpleName ?: "null"}, " +
                "software=${swEncoder?.javaClass?.simpleName ?: "null"}"
        )
        return when {
            hwEncoder != null && swEncoder != null -> VideoEncoderFallback(swEncoder, hwEncoder)
            hwEncoder != null -> hwEncoder
            swEncoder != null -> swEncoder
            else -> null
        }
    }

    private companion object {
        const val TAG = "LoggingVideoEncoderFactory"
    }
}
