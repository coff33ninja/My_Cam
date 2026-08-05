package com.mycam.app.capture

import androidx.camera.core.ImageProxy

/**
 * Receives analysis frames from [CameraController]. Exactly one consumer is
 * active at a time — the QR scanner while pairing, or the WebRTC frame sink
 * while streaming. The consumer must call [ImageProxy.close] when done.
 */
interface AnalysisFrameConsumer {
    fun onFrame(image: ImageProxy)
}
