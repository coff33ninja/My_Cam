package com.mycam.app.settings

import android.graphics.Typeface
import android.os.Bundle
import android.text.InputType
import android.view.Gravity
import android.view.ViewGroup
import android.widget.Button
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.appcompat.app.AlertDialog
import androidx.appcompat.app.AppCompatActivity
import com.mycam.app.R
import com.mycam.app.core.StreamController
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch

/**
 * Settings screen for managing known PCs. Lets the user add/remove pairing
 * targets (host:port) and connect to any of them. Connecting requests a fresh
 * pairing token from the PC over HTTP (QR tokens are single-use), then starts
 * the normal signaling + WebRTC flow via [StreamController].
 */
class SettingsActivity : AppCompatActivity() {

    private val store by lazy { PcStore(this) }
    private val controller by lazy { StreamController.get(applicationContext) }
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Main)

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        setContentView(R.layout.activity_settings)
        findViewById<Button>(R.id.btn_add).setOnClickListener { showAddDialog() }
        renderList()
    }

    override fun onDestroy() {
        scope.cancel()
        super.onDestroy()
    }

    private fun renderList() {
        val container = findViewById<LinearLayout>(R.id.pc_list)
        container.removeAllViews()
        val pcs = store.all()
        if (pcs.isEmpty()) {
            container.addView(
                TextView(this).apply {
                    text = getString(R.string.pcs_empty)
                    setPadding(24, 24, 24, 24)
                    setTextColor(0xFF9E9E9E.toInt())
                },
            )
            return
        }
        for (pc in pcs) container.addView(row(pc))
    }

    private fun row(pc: SavedPc): LinearLayout =
        LinearLayout(this).apply {
            orientation = LinearLayout.HORIZONTAL
            gravity = Gravity.CENTER_VERTICAL
            setPadding(16, 12, 16, 12)

            val info = LinearLayout(this@SettingsActivity).apply {
                orientation = LinearLayout.VERTICAL
                layoutParams = LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f)
                addView(
                    TextView(this@SettingsActivity).apply {
                        text = pc.name
                        textSize = 16f
                        typeface = Typeface.DEFAULT_BOLD
                        setTextColor(0xFFFFFFFF.toInt())
                    },
                )
                addView(
                    TextView(this@SettingsActivity).apply {
                        text = "${pc.host}:${pc.port}"
                        textSize = 13f
                        setTextColor(0xFFAAAAAA.toInt())
                    },
                )
            }
            addView(info)

            val connect = Button(this@SettingsActivity).apply {
                text = getString(R.string.pc_connect)
                setOnClickListener { connectTo(pc, this) }
            }
            addView(connect)

            val remove = Button(this@SettingsActivity).apply {
                text = getString(R.string.pc_remove)
                setOnClickListener {
                    store.remove(pc.id)
                    renderList()
                }
            }
            addView(remove)
        }

    private fun connectTo(pc: SavedPc, btn: Button) {
        btn.isEnabled = false
        scope.launch {
            controller.connectToPc(pc.host, pc.port) { ok ->
                btn.isEnabled = true
                if (ok) {
                    Toast.makeText(
                        this@SettingsActivity,
                        getString(R.string.pc_connecting, pc.name),
                        Toast.LENGTH_SHORT,
                    ).show()
                    finish()
                } else {
                    Toast.makeText(
                        this@SettingsActivity,
                        getString(R.string.pc_connect_failed, "${pc.host}:${pc.port}"),
                        Toast.LENGTH_LONG,
                    ).show()
                }
            }
        }
    }

    private fun showAddDialog() {
        val name = EditText(this).apply { hint = getString(R.string.pc_hint_name) }
        val host = EditText(this).apply { hint = getString(R.string.pc_hint_host) }
        val port = EditText(this).apply {
            hint = getString(R.string.pc_hint_port)
            inputType = InputType.TYPE_CLASS_NUMBER
        }
        val fields = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(24, 12, 24, 0)
            addView(name)
            addView(host)
            addView(port)
        }
        val dialog = AlertDialog.Builder(this)
            .setTitle(R.string.pcs_add_title)
            .setView(fields)
            .setPositiveButton(R.string.pc_save, null)
            .setNegativeButton(R.string.pc_cancel, null)
            .show()

        dialog.getButton(AlertDialog.BUTTON_POSITIVE).setOnClickListener {
            val hostText = host.text.toString().trim()
            val portText = port.text.toString()
            when {
                hostText.isEmpty() -> toast(R.string.pc_err_host)
                portText.toIntOrNull() !in 1..65535 -> toast(R.string.pc_err_port)
                else -> {
                    store.add(name.text.toString(), hostText, portText.toInt())
                    dialog.dismiss()
                    renderList()
                }
            }
        }
    }

    private fun toast(resId: Int) {
        Toast.makeText(this, resId, Toast.LENGTH_SHORT).show()
    }
}
