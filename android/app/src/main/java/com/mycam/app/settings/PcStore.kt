package com.mycam.app.settings

import android.content.Context
import org.json.JSONArray
import org.json.JSONObject

/**
 * Persists known PC pairing targets (host:port) so the user can reconnect to
 * any of them without re-scanning a QR. Pairing tokens are single-use with a
 * 60s TTL on the PC side, so only host/port/name are stored here — a fresh
 * token is requested over HTTP when connecting ([PcConnector]).
 */
data class SavedPc(
    val id: String,
    val name: String,
    val host: String,
    val port: Int,
)

class PcStore(context: Context) {
    private val prefs = context.applicationContext
        .getSharedPreferences(PREFS, Context.MODE_PRIVATE)

    fun all(): List<SavedPc> {
        val raw = prefs.getString(KEY_PCS, "[]") ?: return emptyList()
        val arr = try {
            JSONArray(raw)
        } catch (t: Throwable) {
            return emptyList()
        }
        val out = ArrayList<SavedPc>(arr.length())
        for (i in 0 until arr.length()) {
            val o = arr.optJSONObject(i) ?: continue
            val host = o.optString("host").trim().takeIf { it.isNotEmpty() } ?: continue
            val port = o.optInt("port")
            if (port !in 1..65535) continue
            out += SavedPc(
                id = o.optString("id", "$host:$port"),
                name = o.optString("name", host),
                host = host,
                port = port,
            )
        }
        return out
    }

    fun get(id: String): SavedPc? = all().firstOrNull { it.id == id }

    /** Adds a PC (or overwrites the entry with the same host:port). */
    fun add(name: String, host: String, port: Int): SavedPc {
        val pc = SavedPc(
            id = "$host:$port",
            name = name.trim().ifBlank { host },
            host = host,
            port = port,
        )
        save(all().filterNot { it.id == pc.id } + pc)
        return pc
    }

    fun remove(id: String) {
        save(all().filterNot { it.id == id })
    }

    private fun save(list: List<SavedPc>) {
        val arr = JSONArray()
        for (pc in list) {
            arr.put(
                JSONObject()
                    .put("id", pc.id)
                    .put("name", pc.name)
                    .put("host", pc.host)
                    .put("port", pc.port),
            )
        }
        prefs.edit().putString(KEY_PCS, arr.toString()).apply()
    }

    companion object {
        private const val PREFS = "pcs"
        private const val KEY_PCS = "saved_pcs"
    }
}
