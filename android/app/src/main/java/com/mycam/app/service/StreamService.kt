package com.mycam.app.service

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.Build
import androidx.core.app.NotificationCompat
import androidx.lifecycle.LifecycleService
import com.mycam.app.R
import com.mycam.app.core.StreamController

/**
 * Foreground service (SPEC §5): keeps the process + camera alive while
 * streaming. Owns the camera lifecycle (LifecycleService) so the capture
 * use case survives the activity being backgrounded. MainActivity attaches
 * its PreviewView through the shared StreamController.
 */
class StreamService : LifecycleService() {

    companion object {
        private const val CHANNEL_ID = "stream"
        private const val NOTIF_ID = 1
        private const val ACTION_STOP = "com.mycam.app.action.STOP"

        fun start(context: Context) {
            val intent = Intent(context, StreamService::class.java)
            if (Build.VERSION.SDK_INT >= 26) {
                context.startForegroundService(intent)
            } else {
                context.startService(intent)
            }
        }

        fun stop(context: Context) {
            context.stopService(Intent(context, StreamService::class.java))
        }
    }

    private val controller: StreamController by lazy { StreamController.get(this) }

    override fun onCreate() {
        super.onCreate()
        createChannel()
        startForegroundWith(buildNotification("Starting"))
        controller.setLifecycleOwner(this)
        controller.addUi { state, message -> startForegroundWith(buildNotification(describe(state, message))) }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        super.onStartCommand(intent, flags, startId)
        if (intent?.action == ACTION_STOP) {
            stopSelf()
            return START_NOT_STICKY
        }
        return START_STICKY
    }

    override fun onDestroy() {
        StreamController.releaseInstance()
        super.onDestroy()
    }

    private fun describe(state: StreamController.State, message: String): String = when (state) {
        StreamController.State.IDLE -> "Idle"
        StreamController.State.PAIRING -> "Scanning QR code"
        StreamController.State.CONNECTING -> "Connecting"
        StreamController.State.STREAMING -> "Streaming"
        StreamController.State.ERROR -> "Error: $message"
    }

    private fun createChannel() {
        val nm = getSystemService(NotificationManager::class.java)
        val channel = NotificationChannel(
            CHANNEL_ID,
            "Streaming",
            NotificationManager.IMPORTANCE_LOW,
        ).apply { setShowBadge(false) }
        nm.createNotificationChannel(channel)
    }

    private fun buildNotification(text: String): Notification {
        val stopIntent = Intent(this, StreamService::class.java).setAction(ACTION_STOP)
        val pendingStop = PendingIntent.getService(
            this,
            0,
            stopIntent,
            PendingIntent.FLAG_IMMUTABLE,
        )
        return NotificationCompat.Builder(this, CHANNEL_ID)
            .setContentTitle("MyCam")
            .setContentText(text)
            .setSmallIcon(R.drawable.ic_notification)
            .setOngoing(true)
            .addAction(0, "Stop", pendingStop)
            .build()
    }

    private fun startForegroundWith(notification: Notification) {
        if (Build.VERSION.SDK_INT >= 29) {
            startForeground(
                NOTIF_ID,
                notification,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_CAMERA or
                    ServiceInfo.FOREGROUND_SERVICE_TYPE_MICROPHONE,
            )
        } else {
            startForeground(NOTIF_ID, notification)
        }
    }
}
