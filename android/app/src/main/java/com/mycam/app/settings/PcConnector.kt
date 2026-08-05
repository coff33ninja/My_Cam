package com.mycam.app.settings

import com.mycam.app.signaling.PairingUri
import org.json.JSONObject
import java.net.HttpURLConnection
import java.net.URL

/**
 * Reconnects to a previously saved PC without a QR code: asks the PC's
 * signaling server for a fresh pairing token over HTTP (`POST /api/pair/start`,
 * which also feeds the dashboard QR) and rebuilds the pairing URI from the
 * returned `qr_data`. The host advertised in `qr_data` is replaced by the host
 * the user saved, since that is what actually reached the PC.
 */
object PcConnector {
    fun requestPairing(host: String, port: Int): PairingUri? {
        val conn = URL("http://$host:$port/api/pair/start").openConnection() as HttpURLConnection
        try {
            conn.requestMethod = "POST"
            conn.connectTimeout = 5_000
            conn.readTimeout = 5_000
            if (conn.responseCode != HttpURLConnection.HTTP_OK) return null
            val body = conn.inputStream.bufferedReader().readText()
            val qr = JSONObject(body).optString("qr_data")
            return PairingUri.parse(qr)?.copy(host = host)
        } catch (t: Throwable) {
            return null
        } finally {
            conn.disconnect()
        }
    }
}
