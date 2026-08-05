package com.mycam.app.transport

/**
 * Outgoing signaling relay — implemented by the WebSocket client. The
 * controller pushes its local SDP/ICE to the PC through this; answer and
 * remote ICE arrive back via [WebRtcListener].
 */
interface SignalingRelay {
    fun sendOffer(sdp: String)
    fun sendAnswer(sdp: String)
    fun sendIce(candidateJson: String)
    fun close()
}

/** Callbacks fired by [WebRtcController]. */
interface WebRtcListener {
    /** One local ICE candidate, ready to relay (as ICE candidate JSON). */
    fun onLocalIceCandidate(candidateJson: String)

    /** PeerConnection state string, e.g. "connected", "disconnected". */
    fun onPeerStateChanged(state: String)

    /** JSON text received on the "control" data channel. */
    fun onControlMessage(text: String)

    /** Data channel opened (send capability_report once here). */
    fun onControlOpen()
}
