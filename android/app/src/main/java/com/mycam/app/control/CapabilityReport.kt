package com.mycam.app.control

import org.json.JSONArray
import org.json.JSONObject

/**
 * Capability report (phone -> PC), probed from Camera2 characteristics +
 * MediaCodec, never marketing specs (docs/SPEC.md §7.1). Field names and
 * shapes mirror internal/control/report.go on the PC side.
 */
data class DeviceInfo(
    val manufacturer: String,
    val model: String,
    val android: String,
    val fingerprint: String,
) {
    fun toJson(): JSONObject = JSONObject()
        .put("manufacturer", manufacturer)
        .put("model", model)
        .put("android", android)
        .put("fingerprint", fingerprint)
}

data class CameraInfo(
    val id: String,
    val facing: String, // front | rear | external
    val sizes: List<IntArray>, // [width, height, fps] triplets
    val encoders: List<String>, // e.g. ["h264", "h265"]
    val hardwareLevel: String,
    val capabilities: List<String>,
    val quirks: List<String> = emptyList(),
) {
    fun toJson(): JSONObject = JSONObject()
        .put("id", id)
        .put("facing", facing)
        .put("sizes", JSONArray().apply { sizes.forEach { put(JSONArray().apply { it.forEach(::put) }) } })
        .put("encoders", JSONArray(encoders))
        .put("hardware_level", hardwareLevel)
        .put("capabilities", JSONArray(capabilities))
        .put("quirks", JSONArray(quirks))
}

data class CapabilityReport(
    val device: DeviceInfo,
    val cameras: List<CameraInfo>,
) {
    fun toJson(): JSONObject = JSONObject()
        .put("device", device.toJson())
        .put("cameras", JSONArray().apply { cameras.forEach { put(it.toJson()) } })

    fun toEnvelope(): JSONObject =
        ControlMessages.envelope(MsgTypes.CAPABILITY_REPORT).put(Fields.REPORT, toJson())
}

/** Telemetry payload (SPEC §5). Field names mirror internal/control/report.go. */
data class Telemetry(
    val battery: Int, // percent, -1 unknown
    val temperature: Float, // degrees C, NaN unknown
    val wifiRssi: Int, // dBm, 0 unknown
    val encodeFps: Int,
    val encodeBitrate: Long, // bits/sec
    val thermalState: String, // nominal | light | severe | shutdown
) {
    fun toJson(): JSONObject = JSONObject()
        .apply {
            if (battery >= 0) put("battery", battery)
            if (temperature.isFinite()) put("temperature", temperature.toDouble())
            if (wifiRssi != 0) put("wifi_rssi", wifiRssi)
            if (encodeFps > 0) put("encode_fps", encodeFps)
            if (encodeBitrate > 0) put("encode_bitrate", encodeBitrate)
            put("thermal_state", thermalState)
        }

    fun toEnvelope(): JSONObject =
        ControlMessages.envelope(MsgTypes.TELEMETRY).put(Fields.TELEMETRY, toJson())
}

/** Reply to the PC's E2E handshake (SPEC §15.2). Mirrors SystemCheckResult. */
data class SystemCheckResult(
    val ok: Boolean,
    val encodeFps: Double,
    val bitrate: Long,
    val codec: String,
    val errors: String,
    val startedMs: Long,
) {
    fun toJson(): JSONObject = JSONObject()
        .put("ok", ok)
        .apply {
            if (encodeFps > 0) put("encode_fps", encodeFps)
            if (bitrate > 0) put("bitrate", bitrate)
            if (codec.isNotEmpty()) put("codec", codec)
            if (errors.isNotEmpty()) put("errors", errors)
            if (startedMs > 0) put("started_ms", startedMs)
        }

    fun toEnvelope(): JSONObject =
        ControlMessages.envelope(MsgTypes.SYSTEM_CHECK_RESULT).put(Fields.CHECK_RESULT, toJson())
}

/** Payloads for the set_* commands the PC sends. */
data class SetSource(val source: String)
data class SetTorch(val on: Boolean)
data class SetQuality(val width: Int, val height: Int, val fps: Int, val bitrate: Int)
data class SetZoom(val zoom: Float)
data class SetAudio(val on: Boolean)
data class SystemCheck(val width: Int, val height: Int, val fps: Int, val samples: Int)

/** Parses the JSON params object of a command message into typed data. */
object Params {
    fun setSource(o: JSONObject) = SetSource(o.optString("source", Facing.REAR))
    fun setTorch(o: JSONObject) = SetTorch(o.optBoolean("on", false))
    fun setAudio(o: JSONObject) = SetAudio(o.optBoolean("on", false))
    fun setZoom(o: JSONObject) = SetZoom(o.optDouble("zoom", 1.0).toFloat())

    fun setQuality(o: JSONObject) = SetQuality(
        width = o.optInt("width"),
        height = o.optInt("height"),
        fps = o.optInt("fps"),
        bitrate = o.optInt("bitrate"),
    )

    fun systemCheck(o: JSONObject) = SystemCheck(
        width = o.optInt("width", 1280),
        height = o.optInt("height", 720),
        fps = o.optInt("fps", 30),
        samples = o.optInt("samples", 30),
    )
}
