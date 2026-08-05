package com.mycam.app.control

/**
 * Message type constants, mirroring docs/SPEC.md §5 and
 * internal/control/control.go on the PC side. Every data-channel message
 * is a JSON object with a "type" field plus one optional payload field.
 */
object MsgTypes {
    const val CAPABILITY_REPORT = "capability_report"
    const val SET_SOURCE = "set_source"
    const val SET_TORCH = "set_torch"
    const val SET_QUALITY = "set_quality"
    const val SET_ZOOM = "set_zoom"
    const val SET_AUDIO = "set_audio"
    const val TELEMETRY = "telemetry"
    const val STREAM_EVENT = "stream_event"
    const val PROBE_RESULT = "probe_result"
    const val PING = "ping"
    const val PONG = "pong"
    const val SYSTEM_CHECK = "system_check"
    const val SYSTEM_CHECK_RESULT = "system_check_result"
    const val ERROR = "error"
}

/** stream_event payload values. */
object EventTypes {
    const val STARTED = "started"
    const val STOPPED = "stopped"
    const val ERROR = "error"
    const val THROTTLED = "throttled"
}

/** Camera facing values used by set_source and capability_report. */
object Facing {
    const val FRONT = "front"
    const val REAR = "rear"
    const val EXTERNAL = "external"
    const val OFF = "off"
}

/** Payload field names used in the JSON envelope. */
object Fields {
    const val TYPE = "type"
    const val ID = "id"
    const val PARAMS = "params"
    const val REPORT = "report"
    const val TELEMETRY = "telemetry"
    const val EVENT = "event"
    const val REASON = "reason"
    const val PROBE = "probe"
    const val CHECK_RESULT = "check_result"
    const val TS = "ts"
}

/**
 * Builds the JSON envelope shared by every data-channel message:
 * {"type": "...", "ts": <unix ms>, ...payload}. Exactly one payload
 * field is set, selected by type (SPEC §5).
 */
object ControlMessages {
    fun envelope(type: String): org.json.JSONObject =
        org.json.JSONObject().put(Fields.TYPE, type).put(Fields.TS, System.currentTimeMillis())

    fun withParams(type: String, params: org.json.JSONObject): org.json.JSONObject =
        envelope(type).put(Fields.PARAMS, params)

    fun streamEvent(event: String, reason: String? = null): org.json.JSONObject =
        envelope(MsgTypes.STREAM_EVENT).put(Fields.EVENT, event).also { jo ->
            if (reason != null) jo.put(Fields.REASON, reason)
        }
}
