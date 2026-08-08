package com.mycam.app.transport

import android.content.Context
import android.util.Log
import androidx.camera.core.ImageProxy
import com.mycam.app.capture.AnalysisFrameConsumer
import com.mycam.app.capture.YuvConverter
import org.json.JSONObject
import org.webrtc.AudioSource
import org.webrtc.AudioTrack
import org.webrtc.DataChannel
import org.webrtc.DefaultVideoDecoderFactory
import org.webrtc.EglBase
import org.webrtc.IceCandidate
import org.webrtc.MediaConstraints
import org.webrtc.MediaStreamTrack
import org.webrtc.PeerConnection
import org.webrtc.PeerConnectionFactory
import org.webrtc.RTCStatsCollectorCallback
import org.webrtc.RTCStatsReport
import org.webrtc.RtpSender
import org.webrtc.RtpTransceiver
import org.webrtc.SdpObserver
import org.webrtc.SessionDescription
import org.webrtc.VideoSource
import org.webrtc.VideoTrack
import java.nio.ByteBuffer
import java.util.Locale
import java.util.concurrent.atomic.AtomicBoolean

/**
 * Phone-side WebRTC endpoint (docs/SPEC.md §5): one H.264 video track plus
 * a "control" data channel, no STUN/TURN (LAN-only host candidates).
 *
 * Capture frames are pushed into the [videoSource] via [WebRtcFrameSink];
 * WebRTC's MediaCodec-backed hardware encoder (DefaultVideoEncoderFactory)
 * does the H.264 encode. mDNS candidate obfuscation is disabled so the PC's
 * Pion agent receives real host IPs on the local network.
 */
class WebRtcController private constructor(context: Context) {
    companion object {
        private const val TAG = "WebRtcController"
        private const val CONTROL_CHANNEL = "control"
        private const val H264_FMTP = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f"
        private const val REPORT_EVERY = 120

        @Volatile
        private var instance: WebRtcController? = null

        @Synchronized
        fun get(context: Context): WebRtcController {
            instance?.let { return it }
            PeerConnectionFactory.initialize(
                PeerConnectionFactory.InitializationOptions.builder(context.applicationContext)
                    // Disable mDNS candidate obfuscation: the PC's Pion ICE
                    // is reachable via plain host candidates on the LAN.
                    .setFieldTrials("WebRTC-MDnsObfuscationEnabled/Disabled/")
                    .createInitializationOptions()
            )
            val ctrl = WebRtcController(context)
            instance = ctrl
            return ctrl
        }

        fun releaseInstance() {
            instance?.teardown()
            instance = null
        }
    }

    private val appContext = context.applicationContext
    private val rootEglBase: EglBase = EglBase.create()
    private val factory: PeerConnectionFactory

    private var peerConnection: PeerConnection? = null
    private var listener: WebRtcListener? = null
    private var relay: SignalingRelay? = null
    private var controlChannel: DataChannel? = null
    private var videoSender: RtpSender? = null

    /** True once teardown() runs; in-flight analyzer frames are dropped. */
    @Volatile
    private var disposed = false

    val videoSource: VideoSource by lazy { factory.createVideoSource(false) }
    val videoTrack: VideoTrack by lazy { factory.createVideoTrack("mycam-video", videoSource) }

    private val audioSource: AudioSource by lazy { factory.createAudioSource(MediaConstraints()) }
    val audioTrack: AudioTrack by lazy {
        factory.createAudioTrack("mycam-audio", audioSource).also { it.setEnabled(false) }
    }

    private var statsState = StatsState()

    init {
        val encoderFactory = LoggingVideoEncoderFactory(rootEglBase.eglBaseContext, true, true)
        val decoderFactory = DefaultVideoDecoderFactory(rootEglBase.eglBaseContext)
        factory = PeerConnectionFactory.builder()
            .setVideoEncoderFactory(encoderFactory)
            .setVideoDecoderFactory(decoderFactory)
            .createPeerConnectionFactory()
    }

    /**
     * Builds the peer connection (video track + control channel) without
     * touching the network. Call before creating the offer.
     */
    fun preparePeerConnection(relay: SignalingRelay, listener: WebRtcListener): Boolean {
        this.relay = relay
        this.listener = listener
        val pc = factory.createPeerConnection(
            PeerConnection.RTCConfiguration(emptyList()),
            peerObserver()
        ) ?: run {
            Log.e(TAG, "createPeerConnection returned null")
            return false
        }
        peerConnection = pc

        // Video track, SEND_ONLY, H.264 first in the offer so the PC's
        // Pion answerer (which picks the first mutually-supported codec)
        // negotiates H.264 rather than VP8.
        val init = RtpTransceiver.RtpTransceiverInit(RtpTransceiver.RtpTransceiverDirection.SEND_ONLY)
        val transceiver = pc.addTransceiver(videoTrack, init)
        videoSender = transceiver.sender
        val caps = factory.getRtpSenderCapabilities(MediaStreamTrack.MediaType.MEDIA_TYPE_VIDEO)
        val h264 = caps.codecs.filter { it.name.equals("H264", ignoreCase = true) }
        if (h264.isNotEmpty()) {
            transceiver.setCodecPreferences(h264)
        } else {
            Log.w(TAG, "H264 not in sender capabilities, negotiating default codecs")
        }

        // Audio track (Opus), disabled until set_audio on.
        pc.addTrack(audioTrack, listOf("mycam-audio-stream"))

        // Control data channel (SPEC §5).
        val dc = pc.createDataChannel(CONTROL_CHANNEL, DataChannel.Init())
        controlChannel = dc
        dc.registerObserver(dataChannelObserver(dc))
        return true
    }

    /** Frame consumer that pushes CameraX analysis frames into the WebRTC source. */
    fun frameSink(): AnalysisFrameConsumer = object : AnalysisFrameConsumer {
        override fun onFrame(image: ImageProxy) {
            // A frame may be in flight when the peer drops and the controller
            // is torn down; pushing into a disposed native videoSource crashes
            // the process, so drop the frame instead.
            if (disposed) {
                image.close()
                return
            }
            try {
                val t0 = System.nanoTime()
                val buffer = YuvConverter.imageToI420(image)
                val t1 = System.nanoTime()
                val frame = YuvConverter.toVideoFrame(
                    buffer,
                    image.imageInfo.rotationDegrees,
                    System.nanoTime(),
                )
                videoSource.capturerObserver.onFrameCaptured(frame)
                frameStats.record(t0, t1)
            } catch (t: Throwable) {
                Log.w(TAG, "frame push failed: ${t.message}")
            } finally {
                image.close()
            }
        }
    }

    /** Lightweight consumer telemetry: delivered fps + I420 convert cost. */
    private class FrameStats {
        var frames = 0
        var windowStartNs = 0L
        var convertNs = 0L

        fun record(captureStartNs: Long, afterConvertNs: Long) {
            if (frames == 0) windowStartNs = captureStartNs
            frames++
            convertNs += afterConvertNs - captureStartNs
            if (frames >= REPORT_EVERY) {
                val elapsedMs = (System.nanoTime() - windowStartNs) / 1_000_000
                val fps = frames * 1000.0 / elapsedMs.coerceAtLeast(1)
                Log.i(
                    TAG,
                    String.format(
                        Locale.US,
                        "consumer: frames=%d fps=%.1f avgConvert=%.2fms elapsed=%dms",
                        frames, fps, convertNs / frames / 1_000_000.0, elapsedMs,
                    )
                )
                frames = 0
                convertNs = 0
            }
        }
    }

    private val frameStats = FrameStats()

    fun createOffer() {
        val pc = peerConnection ?: return
        pc.createOffer(object : SdpObserver {
            override fun onCreateSuccess(description: SessionDescription) {
                pc.setLocalDescription(sdpObserver(), description)
                relay?.sendOffer(description.description)
            }

            override fun onCreateFailure(p0: String?) {
                Log.e(TAG, "createOffer failed: $p0")
            }

            override fun onSetSuccess() {}
            override fun onSetFailure(p0: String?) = Unit
        }, peerConnectionParams())
    }

    fun setRemoteAnswer(sdp: String) {
        peerConnection?.setRemoteDescription(
            sdpObserver(),
            SessionDescription(SessionDescription.Type.ANSWER, sdp),
        )
    }

    fun addRemoteIce(candidate: IceCandidate) {
        peerConnection?.addIceCandidate(candidate)
    }

    fun setVideoEnabled(enabled: Boolean) {
        videoTrack.setEnabled(enabled)
    }

    fun setAudioEnabled(enabled: Boolean) {
        audioTrack.setEnabled(enabled)
    }

    /**
     * Caps the H.264 encoder bitrate via the sender's RTP parameters. Call once
     * the connection is up (negotiation has assigned an ssrc). WebRTC's rate
     * control will drop below the cap on transport congestion but never above
     * it, keeping the camera feed as crisp as the link allows.
     */
    fun setVideoMaxBitrate(maxBps: Int) {
        val sender = videoSender ?: return
        try {
            val params = sender.parameters
            params.encodings.forEach { it.maxBitrateBps = maxBps }
            sender.setParameters(params)
        } catch (t: Throwable) {
            Log.w(TAG, "setParameters failed: ${t.message}")
        }
    }

    fun sendControl(text: String) {
        controlChannel?.send(
            DataChannel.Buffer(ByteBuffer.wrap(text.toByteArray(Charsets.UTF_8)), false),
        )
    }

    /**
     * Asynchronous stats snapshot (outbound-rtp video): encode fps and
     * bitrate sampled between calls. Delivered on the calling thread's
     * stats callback.
     */
    fun sampleStats(onResult: (encodeFps: Int, bitrateBps: Long) -> Unit) {
        val pc = peerConnection ?: return
        pc.getStats(object : RTCStatsCollectorCallback {
            override fun onStatsDelivered(report: RTCStatsReport) {
                var framesEncoded = 0L
                var bytesSent = 0L
                var nowUs = 0.0
                report.getStatsMap().values.forEach { stat ->
                    if (stat.type == "outbound-rtp") {
                        val members = stat.getMembers()
                        if ((members["kind"] as? String) == "video" ||
                            (members["mediaType"] as? String) == "video"
                        ) {
                            framesEncoded = (members["framesEncoded"] as? Number)?.toLong() ?: framesEncoded
                            bytesSent = (members["bytesSent"] as? Number)?.toLong() ?: bytesSent
                            nowUs = stat.getTimestampUs()
                        }
                    }
                }
                val result = statsState.update(framesEncoded, bytesSent, nowUs)
                onResult(result.first, result.second)
            }
        })
    }

    fun teardown() {
        disposed = true
        val pc = peerConnection
        peerConnection = null
        controlChannel = null
        videoSender = null
        if (pc != null) {
            pc.close()
            pc.dispose()
        }
        rootEglBase.release()
        factory.dispose()
    }

    private fun peerConnectionParams(): org.webrtc.MediaConstraints =
        org.webrtc.MediaConstraints().apply {
            optional.add(org.webrtc.MediaConstraints.KeyValuePair("DtlsSrtpKeyAgreement", "true"))
        }

    private fun sdpObserver(): SdpObserver = object : SdpObserver {
        override fun onCreateSuccess(p0: SessionDescription?) {}
        override fun onCreateFailure(p0: String?) = Unit
        override fun onSetSuccess() {
            Log.d(TAG, "local description set")
        }

        override fun onSetFailure(p0: String?) {
            Log.e(TAG, "set local description failed: $p0")
        }
    }

    private fun peerObserver(): PeerConnection.Observer = object : PeerConnection.Observer {
        override fun onIceCandidate(candidate: IceCandidate) {
            val json = JSONObject()
                .put("candidate", candidate.sdp)
                .put("sdpMid", candidate.sdpMid)
                .put("sdpMLineIndex", candidate.sdpMLineIndex)
            listener?.onLocalIceCandidate(json.toString())
        }

        override fun onConnectionChange(newState: PeerConnection.PeerConnectionState) {
            listener?.onPeerStateChanged(newState.toString())
        }

        override fun onIceConnectionChange(newState: PeerConnection.IceConnectionState) = Unit
        override fun onStandardizedIceConnectionChange(newState: PeerConnection.IceConnectionState) = Unit
        override fun onIceConnectionReceivingChange(p0: Boolean) = Unit
        override fun onIceGatheringChange(p0: PeerConnection.IceGatheringState) = Unit
        override fun onIceCandidatesRemoved(p0: Array<out IceCandidate>?) = Unit
        override fun onSignalingChange(p0: PeerConnection.SignalingState) = Unit
        override fun onAddStream(p0: org.webrtc.MediaStream?) = Unit
        override fun onRemoveStream(p0: org.webrtc.MediaStream?) = Unit
        override fun onDataChannel(p0: DataChannel?) = Unit
        override fun onRenegotiationNeeded() = Unit
        override fun onAddTrack(p0: org.webrtc.RtpReceiver?, p1: Array<out org.webrtc.MediaStream>?) = Unit
    }

    private fun dataChannelObserver(dc: DataChannel): DataChannel.Observer =
        object : DataChannel.Observer {
            override fun onBufferedAmountChange(p0: Long) = Unit

            override fun onStateChange() {
                Log.d(TAG, "control channel state: ${dc.state()}")
                if (dc.state() == DataChannel.State.OPEN) {
                    listener?.onControlOpen()
                }
            }

            override fun onMessage(buffer: DataChannel.Buffer) {
                if (!buffer.binary) {
                    val data = buffer.data
                    val bytes = ByteArray(data.remaining())
                    data.get(bytes)
                    listener?.onControlMessage(String(bytes))
                }
            }
        }

    /** Delta sampler for outbound-rtp video stats. */
    private class StatsState {
        private val hasPrevious = AtomicBoolean(false)
        private var lastFrames = 0L
        private var lastBytes = 0L
        private var lastUs = 0.0

        @Synchronized
        fun update(frames: Long, bytes: Long, nowUs: Double): Pair<Int, Long> {
            if (!hasPrevious.get() || nowUs <= lastUs) {
                hasPrevious.set(true)
                lastFrames = frames
                lastBytes = bytes
                lastUs = nowUs
                return 0 to 0L
            }
            // Stats timestamps are microseconds, so dt is in seconds. The
            // earlier code divided by 1e6 (seconds) yet multiplied fps/bitrate
            // by 1000 as if dt were ms, over-reporting both by 1000x
            // (enfps=3498 was really ~3.5 fps).
            val dt = (nowUs - lastUs) / 1_000_000.0 // seconds
            val encodeFps = if (dt > 0) ((frames - lastFrames) / dt).toInt() else 0
            val bitrate = if (dt > 0) ((bytes - lastBytes) * 8.0 / dt).toLong() else 0L
            lastFrames = frames
            lastBytes = bytes
            lastUs = nowUs
            return encodeFps to bitrate
        }
    }
}
