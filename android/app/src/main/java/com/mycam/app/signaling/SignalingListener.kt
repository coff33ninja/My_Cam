package com.mycam.app.signaling

/** Incoming signaling messages from the PC relay. */
interface SignalingListener {
    /** WS connected; the caller should create+send the offer. */
    fun onWsOpen()

    /** {"type":"answer","sdp":...} */
    fun onAnswer(sdp: String)

    /** {"type":"ice","candidate":{...}} */
    fun onRemoteIce(candidateJson: String)

    fun onWsClosed(reason: String?)
    fun onWsError(t: Throwable)
}
