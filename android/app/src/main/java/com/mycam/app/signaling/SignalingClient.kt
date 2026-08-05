package com.mycam.app.signaling

import android.util.Log
import com.mycam.app.transport.SignalingRelay
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import okhttp3.WebSocket
import okhttp3.WebSocketListener
import java.util.concurrent.TimeUnit

/**
 * WebSocket signaling client (SPEC §5). Carries the SDP offer/answer and ICE
 * candidates to/from the PC's `/ws?token=` endpoint and relays them into the
 * WebRTC controller. Also implements [SignalingRelay] so the controller can
 * push local SDP/ICE out.
 */
class SignalingClient(
    private val pair: PairingUri,
    private val listener: SignalingListener,
) : SignalingRelay {

    companion object {
        private const val TAG = "SignalingClient"
    }

    private val httpClient = OkHttpClient.Builder()
        .readTimeout(0, TimeUnit.MILLISECONDS)
        .pingInterval(20, TimeUnit.SECONDS)
        .build()

    private var ws: WebSocket? = null

    fun connect() {
        val request = Request.Builder().url(pair.webSocketUrl()).build()
        ws = httpClient.newWebSocket(
            request,
            object : WebSocketListener() {
                override fun onOpen(webSocket: WebSocket, response: Response) {
                    listener.onWsOpen()
                }

                override fun onMessage(webSocket: WebSocket, text: String) {
                    dispatch(text)
                }

                override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
                    Log.w(TAG, "ws failure: ${t.message}")
                    listener.onWsError(t)
                }

                override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
                    listener.onWsClosed(reason)
                }
            },
        )
    }

    private fun dispatch(text: String) {
        val obj = try {
            org.json.JSONObject(text)
        } catch (t: Throwable) {
            return
        }
        when (obj.optString("type")) {
            "answer" -> listener.onAnswer(obj.optString("sdp"))
            "ice" -> {
                val cand = obj.optJSONObject("candidate")
                if (cand != null) {
                    listener.onRemoteIce(cand.toString())
                }
            }
        }
    }

    override fun sendOffer(sdp: String) {
        ws?.send(org.json.JSONObject().put("type", "offer").put("sdp", sdp).toString())
    }

    override fun sendAnswer(sdp: String) {
        ws?.send(org.json.JSONObject().put("type", "answer").put("sdp", sdp).toString())
    }

    override fun sendIce(candidateJson: String) {
        ws?.send(
            org.json.JSONObject()
                .put("type", "ice")
                .put("candidate", org.json.JSONObject(candidateJson))
                .toString(),
        )
    }

    override fun close() {
        ws?.close(1000, "client closing")
        ws = null
        httpClient.dispatcher.executorService.shutdown()
    }
}
