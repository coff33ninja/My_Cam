package com.mycam.app.telemetry

import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.net.wifi.WifiManager
import android.os.BatteryManager
import android.os.Build
import android.os.PowerManager
import com.mycam.app.control.Telemetry

/**
 * Device telemetry snapshot for the periodic telemetry report (SPEC §5).
 * Encode stats (fps/bitrate) come from the WebRTC outbound-rtp stats
 * sampler; the rest is read live from the OS.
 */
object DeviceTelemetry {
    fun snapshot(context: Context, encodeFps: Int, encodeBitrate: Long): Telemetry {
        val bm = context.getSystemService(Context.BATTERY_SERVICE) as? BatteryManager
        val battery = bm?.getIntProperty(BatteryManager.BATTERY_PROPERTY_CAPACITY) ?: -1
        val temperature = batteryTemperature(context)

        val wifi = context.getSystemService(Context.WIFI_SERVICE) as? WifiManager
        val rssi = try {
            wifi?.connectionInfo?.rssi ?: 0
        } catch (t: Throwable) {
            0
        }

        return Telemetry(
            battery = battery,
            temperature = temperature,
            wifiRssi = rssi,
            encodeFps = encodeFps,
            encodeBitrate = encodeBitrate,
            thermalState = thermalState(context),
        )
    }

    /** Battery temperature (0.1°C) from the sticky battery-changed broadcast. */
    private fun batteryTemperature(context: Context): Float {
        return try {
            val intent = context.registerReceiver(null, IntentFilter(Intent.ACTION_BATTERY_CHANGED))
            val raw = intent?.getIntExtra(BatteryManager.EXTRA_TEMPERATURE, 0) ?: 0
            if (raw > 0) raw / 10f else Float.NaN
        } catch (t: Throwable) {
            Float.NaN
        }
    }

    private fun thermalState(context: Context): String {
        if (Build.VERSION.SDK_INT >= 29) {
            val pm = context.getSystemService(Context.POWER_SERVICE) as? PowerManager ?: return "nominal"
            return when (pm.currentThermalStatus) {
                PowerManager.THERMAL_STATUS_NONE -> "nominal"
                PowerManager.THERMAL_STATUS_LIGHT -> "light"
                PowerManager.THERMAL_STATUS_MODERATE,
                PowerManager.THERMAL_STATUS_SEVERE,
                -> "severe"
                else -> "shutdown"
            }
        }
        return "nominal"
    }
}
