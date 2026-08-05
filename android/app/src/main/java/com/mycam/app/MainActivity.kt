package com.mycam.app

import android.Manifest
import android.content.Intent
import android.content.pm.ActivityInfo
import android.content.pm.PackageManager
import android.content.res.Configuration
import android.database.ContentObserver
import android.os.Build
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.provider.Settings
import android.view.Surface
import android.view.View
import androidx.appcompat.app.AppCompatActivity
import com.mycam.app.core.StreamController
import com.mycam.app.databinding.ActivityMainBinding
import com.mycam.app.service.StreamService
import com.mycam.app.settings.SettingsActivity

class MainActivity : AppCompatActivity(), StreamController.StreamUi {

    private lateinit var binding: ActivityMainBinding
    private val controller: StreamController by lazy { StreamController.get(applicationContext) }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        applyOrientationPolicy()
        binding = ActivityMainBinding.inflate(layoutInflater)
        setContentView(binding.root)
        observeRotationLock()

        StreamService.start(this)

        binding.btnScan.setOnClickListener { controller.restartPairing() }
        binding.btnSwitch.setOnClickListener { controller.toggleCamera() }
        binding.btnTorch.setOnClickListener { controller.toggleTorch() }
        binding.btnStop.setOnClickListener { StreamService.stop(this) }
        binding.btnSettings.setOnClickListener {
            startActivity(Intent(this, SettingsActivity::class.java))
        }

        handleDeepLink(intent)
        requestPermissionsIfNeeded()

        controller.attach(binding.preview)
        controller.addUi(this)
        // Seed the initial display rotation so frames are upright even if the
        // device starts in landscape (before any configuration change).
        controller.onDisplayRotation(currentDisplayRotation())
    }

    override fun onResume() {
        super.onResume()
        applyOrientationPolicy()
    }

    override fun onConfigurationChanged(newConfig: Configuration) {
        super.onConfigurationChanged(newConfig)
        controller.onDisplayRotation(currentDisplayRotation())
    }

    /**
     * Respect the phone's auto-rotate lock: when the user has rotation
     * unlocked, the activity rotates with the device; when the lock is on,
     * we pin to the locked orientation so the camera feed/UI don't flip.
     *
     * Reads both the classic `ACCELEROMETER_ROTATION` flag and, on Android
     * 13+ (MIUI included), the device-state rotation lock in
     * `Settings.Secure`. The quick-settings lock on recent MIUI builds can
     * update the latter without refreshing `ACCELEROMETER_ROTATION`, so we
     * treat either as authoritative.
     */
    private fun applyOrientationPolicy() {
        val locked = isRotationLocked()
        requestedOrientation = if (locked) {
            when (lockedRotation()) {
                Surface.ROTATION_90 -> ActivityInfo.SCREEN_ORIENTATION_LANDSCAPE
                Surface.ROTATION_180 -> ActivityInfo.SCREEN_ORIENTATION_REVERSE_PORTRAIT
                Surface.ROTATION_270 -> ActivityInfo.SCREEN_ORIENTATION_REVERSE_LANDSCAPE
                else -> ActivityInfo.SCREEN_ORIENTATION_PORTRAIT
            }
        } else {
            ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED
        }
    }

    private fun isRotationLocked(): Boolean {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            try {
                val stateLock = Settings.Secure.getString(
                    contentResolver, "device_state_rotation_lock"
                )
                // Colon-delimited "<posture>:<value>:..." pairs. For a handset
                // the current posture is 0; value 1 = locked, 2 = unlocked.
                if (stateLock != null) {
                    val pairs = stateLock.split(":")
                    if (pairs.size >= 2 && pairs[0] == "0") {
                        when (pairs[1]) {
                            "1" -> return true
                            "2" -> return false
                        }
                    }
                }
            } catch (_: SecurityException) {
                // device_state_rotation_lock is @hide on Android 13+ and only
                // readable by system apps; fall back to the public setting.
            }
        }
        return try {
            Settings.System.getInt(contentResolver, Settings.System.ACCELEROMETER_ROTATION) == 0
        } catch (e: Settings.SettingNotFoundException) {
            false
        }
    }

    private fun lockedRotation(): Int = try {
        Settings.System.getInt(contentResolver, Settings.System.USER_ROTATION)
    } catch (e: Settings.SettingNotFoundException) {
        Surface.ROTATION_0
    }

    private val rotationObserver = object : ContentObserver(Handler(Looper.getMainLooper())) {
        override fun onChange(selfChange: Boolean) {
            applyOrientationPolicy()
        }
    }

    private fun observeRotationLock() {
        contentResolver.registerContentObserver(
            Settings.System.CONTENT_URI, true, rotationObserver
        )
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            contentResolver.registerContentObserver(
                Settings.Secure.CONTENT_URI, true, rotationObserver
            )
        }
    }

    private fun stopObservingRotationLock() {
        contentResolver.unregisterContentObserver(rotationObserver)
    }

    @Suppress("DEPRECATION")
    private fun currentDisplayRotation(): Int =
        if (Build.VERSION.SDK_INT >= 30) {
            display.rotation
        } else {
            windowManager.defaultDisplay.rotation
        }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        handleDeepLink(intent)
    }

    override fun onState(state: StreamController.State, message: String) {
        binding.status.text = when (state) {
            StreamController.State.IDLE -> getString(R.string.status_idle)
            StreamController.State.PAIRING -> getString(R.string.status_pairing)
            StreamController.State.CONNECTING -> getString(R.string.status_connecting)
            StreamController.State.STREAMING -> getString(R.string.status_streaming)
            StreamController.State.ERROR -> getString(R.string.status_error, message)
        }
        binding.scanOverlay.visibility =
            if (state == StreamController.State.PAIRING) View.VISIBLE else View.GONE
    }

    override fun onDestroy() {
        stopObservingRotationLock()
        controller.removeUi(this)
        controller.detach()
        super.onDestroy()
    }

    private fun handleDeepLink(intent: Intent?) {
        val uri = intent?.data ?: return
        if (uri.scheme == "mycam") {
            controller.connect(uri.toString())
        }
    }

    private fun requestPermissionsIfNeeded() {
        val perms = mutableListOf(Manifest.permission.CAMERA, Manifest.permission.RECORD_AUDIO)
        if (Build.VERSION.SDK_INT >= 33) perms += Manifest.permission.POST_NOTIFICATIONS
        val missing = perms.filter {
            checkSelfPermission(it) != PackageManager.PERMISSION_GRANTED
        }
        if (missing.isNotEmpty()) {
            requestPermissions(missing.toTypedArray(), 42)
        }
    }
}
