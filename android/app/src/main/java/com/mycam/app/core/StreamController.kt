package com.mycam.app.core

import android.content.Context
import android.os.Handler
import android.os.Looper
import android.util.Log
import androidx.camera.view.PreviewView
import androidx.lifecycle.LifecycleOwner
import com.mycam.app.capture.AnalysisFrameConsumer
import com.mycam.app.capture.CameraController
import com.mycam.app.control.ControlMessages
import com.mycam.app.control.EventTypes
import com.mycam.app.control.Facing
import com.mycam.app.control.MsgTypes
import com.mycam.app.control.Params
import com.mycam.app.pairing.QrScanner
import com.mycam.app.probe.CapabilityProbe
import com.mycam.app.probe.EncodeProbe
import com.mycam.app.settings.PcConnector
import com.mycam.app.signaling.PairingUri
import com.mycam.app.signaling.SignalingClient
import com.mycam.app.signaling.SignalingListener
import com.mycam.app.telemetry.DeviceTelemetry
import com.mycam.app.transport.WebRtcController
import com.mycam.app.transport.WebRtcListener
import kotlinx.coroutines.CoroutineExceptionHandler
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.isActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import org.json.JSONObject
import org.webrtc.IceCandidate

/**
 * Orchestrates the whole phone-side pipeline (SPEC §5): pairing scan ->
 * WebSocket signaling -> WebRTC stream, plus control command dispatch and
 * periodic telemetry. Owned by StreamService; MainActivity attaches the
 * PreviewView and forwards UI actions here.
 */
class StreamController private constructor(context: Context) {
    enum class State { IDLE, PAIRING, CONNECTING, STREAMING, ERROR }

    fun interface StreamUi {
        fun onState(state: State, message: String)
    }

    companion object {
        private const val TAG = "StreamController"
        private const val TELEMETRY_INTERVAL_MS = 2_000L
        // Best-possible streaming resolution; the PC-side quality list degrades
        // this via set_quality when needed. QR scanning stays at 720p to keep
        // the pairing phase light.
        private const val DEFAULT_WIDTH = 1920
        private const val DEFAULT_HEIGHT = 1080
        private const val DEFAULT_FPS = 30
        private const val SCAN_WIDTH = 1280
        private const val SCAN_HEIGHT = 720
        // Upper bound on the H.264 encoder so WebRTC's rate control only has
        // to degrade for the actual transport, not the camera pipeline.
        private const val DEFAULT_BITRATE_BPS = 10_000_000

        @Volatile
        private var instance: StreamController? = null

        @Synchronized
        fun get(context: Context): StreamController {
            instance?.let { return it }
            val ctrl = StreamController(context)
            instance = ctrl
            return ctrl
        }

        fun releaseInstance() {
            instance?.stop()
            instance = null
        }
    }

    private val appContext = context.applicationContext
    private val mainHandler = Handler(Looper.getMainLooper())

    // Stray exceptions from background work (telemetry loop, probe, bind) must
    // never kill the app — log and let the session fail gracefully instead.
    private val coroutineExceptionHandler = CoroutineExceptionHandler { _, t ->
        Log.e(TAG, "coroutine failed", t)
    }
    private val scope = CoroutineScope(
        SupervisorJob() + Dispatchers.Main + coroutineExceptionHandler
    )

    private val uiListeners = java.util.concurrent.CopyOnWriteArrayList<StreamUi>()

    var previewView: PreviewView? = null

    /** Owned by StreamService (LifecycleService) so capture survives the activity. */
    var lifecycleOwner: LifecycleOwner? = null
        private set

    fun setLifecycleOwner(owner: LifecycleOwner?) {
        lifecycleOwner = owner
    }

    fun addUi(listener: StreamUi) {
        uiListeners.addIfAbsent(listener)
        listener.onState(state, stateMessage)
    }

    fun removeUi(listener: StreamUi) {
        uiListeners.remove(listener)
    }

    @Volatile
    private var stateMessage = "idle"

    private val cameraController = CameraController(appContext)
    private val qrScanner = QrScanner(::onQrResult)

    private var webrtc: WebRtcController? = null
    private var signaling: SignalingClient? = null

    @Volatile
    var state: State = State.IDLE
        private set

    // Negotiated quality (set_quality), used when rebinding the analyzer.
    private var width = DEFAULT_WIDTH
    private var height = DEFAULT_HEIGHT
    private var fps = DEFAULT_FPS

    private var telemetryJob: Job? = null

    // ------------------------------------------------------------------
    // Lifecycle
    // ------------------------------------------------------------------

    fun attach(previewView: PreviewView) {
        this.previewView = previewView
    }

    fun detach() {
        previewView = null
    }

    fun stop() {
        telemetryJob?.cancel()
        telemetryJob = null
        if (state == State.STREAMING) {
            sendControl(ControlMessages.streamEvent(EventTypes.STOPPED).toString())
        }
        cameraController.unbind()
        signaling?.close()
        signaling = null
        if (webrtc != null) {
            webrtc = null
            com.mycam.app.transport.WebRtcController.releaseInstance()
        }
        setState(State.IDLE, "stopped")
    }

    /** Re-enter QR pairing after an error or explicit stop. */
    fun restartPairing() {
        if (state == State.PAIRING || state == State.CONNECTING || state == State.STREAMING) return
        stop()
        beginPairing()
    }

    // ------------------------------------------------------------------
    // Pairing
    // ------------------------------------------------------------------

    private fun beginPairing() {
        setState(State.PAIRING, "scanning QR code")
        val pv = previewView ?: return
        val lo = lifecycleOwner ?: return
        scope.launch {
            cameraController.bind(pv, lo, qrScanner, SCAN_WIDTH, SCAN_HEIGHT, DEFAULT_FPS)
        }
    }

    private fun onQrResult(raw: String) {
        val pair = PairingUri.parse(raw) ?: run {
            Log.w(TAG, "ignoring non-pairing QR: $raw")
            return
        }
        mainHandler.post { beginConnect(pair) }
    }

    /** Manual entry path for the pairing URI (QR not scannable). */
    fun connect(raw: String) {
        val pair = PairingUri.parse(raw)
        if (pair == null) {
            setState(State.ERROR, "invalid pairing URI")
            return
        }
        mainHandler.post { beginConnect(pair) }
    }

    /**
     * Reconnect to a previously saved PC (Settings screen): QR tokens are
     * single-use, so request a fresh one over HTTP and connect with it.
     */
    fun connectToPc(host: String, port: Int, onResult: (Boolean) -> Unit) {
        scope.launch {
            val uri = withContext(Dispatchers.IO) { PcConnector.requestPairing(host, port) }
            if (uri != null) {
                beginConnect(uri)
                onResult(true)
            } else {
                onResult(false)
            }
        }
    }

    private fun beginConnect(pair: PairingUri) {
        if (state == State.CONNECTING || state == State.STREAMING) {
            Log.w(TAG, "already active, ignoring new pairing")
            return
        }
        setState(State.CONNECTING, "connecting to ${pair.host}")
        try {
            val wc = WebRtcController.get(appContext)
            val sc = SignalingClient(pair, signalingListener())
            webrtc = wc
            signaling = sc
            if (!wc.preparePeerConnection(sc, webrtcListener())) {
                fail("peer connection setup failed")
                return
            }
            sc.connect()
        } catch (t: Throwable) {
            Log.e(TAG, "connect failed", t)
            fail("connect failed: ${t.message}")
        }
    }

    private fun fail(reason: String) {
        Log.e(TAG, "failing: $reason")
        if (state == State.STREAMING) {
            sendControl(ControlMessages.streamEvent(EventTypes.ERROR, reason).toString())
        }
        // Tear down the camera FIRST: the analyzer is still feeding frames
        // into WebRTC's videoSource, and disposing the factory under a live
        // frame push is a native crash. Unbinding stops the frame flow before
        // the transport is released.
        cameraController.unbind()
        signaling?.close()
        signaling = null
        if (webrtc != null) {
            webrtc = null
            com.mycam.app.transport.WebRtcController.releaseInstance()
        }
        // Do not die on connection loss: keep QR pairing alive so the user can
        // connect to a new/refreshed server (session persists across re-pairs).
        setState(State.IDLE, reason)
        beginPairing()
    }

    // ------------------------------------------------------------------
    // Signaling callbacks (OkHttp threads -> main)
    // ------------------------------------------------------------------

    private fun signalingListener() = object : SignalingListener {
        override fun onWsOpen() {
            mainHandler.post {
                Log.i(TAG, "ws open, creating offer")
                webrtc?.createOffer()
            }
        }

        override fun onAnswer(sdp: String) {
            mainHandler.post { webrtc?.setRemoteAnswer(sdp) }
        }

        override fun onRemoteIce(candidateJson: String) {
            try {
                val c = JSONObject(candidateJson)
                val cand = IceCandidate(
                    c.optString("sdpMid"),
                    c.optInt("sdpMLineIndex"),
                    c.optString("candidate"),
                )
                mainHandler.post { webrtc?.addRemoteIce(cand) }
            } catch (t: Throwable) {
                Log.w(TAG, "bad remote ice: ${t.message}")
            }
        }

        override fun onWsClosed(reason: String?) {
            mainHandler.post { if (state == State.CONNECTING || state == State.STREAMING) fail("signaling closed: $reason") }
        }

        override fun onWsError(t: Throwable) {
            mainHandler.post { if (state == State.CONNECTING || state == State.STREAMING) fail("signaling error: ${t.message}") }
        }
    }

    // ------------------------------------------------------------------
    // WebRTC callbacks
    // ------------------------------------------------------------------

    private fun webrtcListener() = object : WebRtcListener {
        override fun onLocalIceCandidate(candidateJson: String) {
            signaling?.sendIce(candidateJson)
        }

        override fun onPeerStateChanged(state: String) {
            Log.i(TAG, "peer state: $state")
            if (state == "failed" || state == "closed" || state == "disconnected") {
                mainHandler.post { fail("peer $state") }
            }
        }

        override fun onControlMessage(text: String) {
            dispatchControl(text)
        }

        override fun onControlOpen() {
            mainHandler.post { beginStreaming() }
        }
    }

    // ------------------------------------------------------------------
    // Streaming
    // ------------------------------------------------------------------

    private fun beginStreaming() {
        if (state != State.CONNECTING && state != State.PAIRING) return
        setState(State.STREAMING, "streaming")
        val wc = webrtc ?: return
        // Feed camera frames into WebRTC's encoder from now on.
        val pv = previewView
        val lo = lifecycleOwner
        if (pv != null && lo != null) {
            cameraController.setAnalysisResolution(pv, lo, wc.frameSink(), width, height, fps)
        }
        // Cap the encoder at the negotiated ceiling; WebRTC rate control drops
        // below it only when the transport actually can't keep up.
        wc.setVideoMaxBitrate(DEFAULT_BITRATE_BPS)
        sendControl(CapabilityProbe.probe(appContext).toEnvelope().toString())
        sendControl(ControlMessages.streamEvent(EventTypes.STARTED).toString())
        startTelemetry(wc)
    }

    private fun startTelemetry(wc: WebRtcController) {
        telemetryJob?.cancel()
        telemetryJob = scope.launch {
            while (isActive) {
                delay(TELEMETRY_INTERVAL_MS)
                wc.sampleStats { encodeFps, bitrate ->
                    val telemetry = DeviceTelemetry.snapshot(appContext, encodeFps, bitrate)
                    sendControl(telemetry.toEnvelope().toString())
                }
            }
        }
    }

    // ------------------------------------------------------------------
    // Control command dispatch (set_* from the PC)
    // ------------------------------------------------------------------

    private fun dispatchControl(text: String) {
        val obj = try {
            JSONObject(text)
        } catch (t: Throwable) {
            return
        }
        when (obj.optString("type")) {
            MsgTypes.PING -> sendControl(ControlMessages.envelope(MsgTypes.PONG).toString())
            MsgTypes.SET_SOURCE -> {
                val p = Params.setSource(obj.optJSONObject("params") ?: JSONObject())
                mainHandler.post { setSource(p.source) }
            }
            MsgTypes.SET_TORCH -> {
                val p = Params.setTorch(obj.optJSONObject("params") ?: JSONObject())
                mainHandler.post { cameraController.setTorch(p.on) }
            }
            MsgTypes.SET_ZOOM -> {
                val p = Params.setZoom(obj.optJSONObject("params") ?: JSONObject())
                mainHandler.post { cameraController.setLinearZoom(p.zoom) }
            }
            MsgTypes.SET_AUDIO -> {
                val p = Params.setAudio(obj.optJSONObject("params") ?: JSONObject())
                webrtc?.setAudioEnabled(p.on)
            }
            MsgTypes.SET_QUALITY -> {
                val p = Params.setQuality(obj.optJSONObject("params") ?: JSONObject())
                mainHandler.post { setQuality(p.width, p.height, p.fps, p.bitrate) }
            }
            MsgTypes.SYSTEM_CHECK -> {
                val p = Params.systemCheck(obj.optJSONObject("params") ?: JSONObject())
                EncodeProbe.run(p.width, p.height, p.fps, p.samples) { result ->
                    sendControl(result.toEnvelope().toString())
                }
            }
        }
    }

    /**
     * set_quality: apply the negotiated quality. The bitrate cap is applied via
     * the WebRTC sender parameters (bitrate-first degradation step); the
     * resolution/fps change rebinds analysis so the MediaCodec encoder restarts
     * at the new geometry.
     */
    private fun setQuality(newWidth: Int, newHeight: Int, newFps: Int, newBitrateBps: Int) {
        width = newWidth.coerceAtLeast(160)
        height = newHeight.coerceAtLeast(120)
        fps = newFps.coerceIn(5, 60)
        if (newBitrateBps > 0) {
            webrtc?.setVideoMaxBitrate(newBitrateBps)
        }
        val pv = previewView ?: return
        val lo = lifecycleOwner ?: return
        cameraController.setAnalysisResolution(pv, lo, currentConsumer(), width, height, fps)
    }

    private fun currentConsumer(): AnalysisFrameConsumer {
        val wc = webrtc
        return if (state == State.STREAMING && wc != null) wc.frameSink() else qrScanner
    }

    // ------------------------------------------------------------------
    // UI-facing actions
    // ------------------------------------------------------------------

    /**
     * Display rotation changed (orientation switch). Rebinds the camera so the
     * encoded frames stay upright; portrait and landscape both stream crisp.
     */
    fun onDisplayRotation(rotation: Int) {
        val pv = previewView ?: return
        val lo = lifecycleOwner ?: return
        cameraController.setRotation(pv, lo, currentConsumer(), rotation)
    }

    fun toggleCamera() {
        val pv = previewView ?: return
        val lo = lifecycleOwner ?: return
        val target = if (cameraController.isFrontCamera) Facing.REAR else Facing.FRONT
        setSource(target)
    }

    fun setSource(facing: String) {
        val pv = previewView ?: return
        val lo = lifecycleOwner ?: return
        cameraController.setFacing(facing, pv, lo, currentConsumer())
    }

    fun toggleTorch() {
        val on = !torchEnabled
        torchEnabled = on
        cameraController.setTorch(on)
    }

    private var torchEnabled = false

    fun setAudio(on: Boolean) {
        webrtc?.setAudioEnabled(on)
    }

    private fun sendControl(text: String) {
        webrtc?.sendControl(text)
    }

    private fun setState(newState: State, message: String) {
        state = newState
        stateMessage = message
        for (l in uiListeners) l.onState(newState, message)
        Log.i(TAG, "state: $newState — $message")
    }
}
