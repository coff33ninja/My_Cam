package com.mycam.app

import android.Manifest
import android.content.Intent
import android.content.pm.ActivityInfo
import android.content.pm.PackageManager
import android.content.res.Configuration
import android.os.Build
import android.os.Bundle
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
     * we pin to the current orientation so the camera feed/UI don't flip.
     */
    private fun applyOrientationPolicy() {
        val autoRotate = try {
            Settings.System.getInt(contentResolver, Settings.System.ACCELEROMETER_ROTATION)
        } catch (e: Settings.SettingNotFoundException) {
            1
        }
        requestedOrientation = if (autoRotate == 0) {
            ActivityInfo.SCREEN_ORIENTATION_LOCKED
        } else {
            ActivityInfo.SCREEN_ORIENTATION_UNSPECIFIED
        }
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
