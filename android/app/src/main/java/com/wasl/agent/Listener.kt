package com.wasl.agent

import android.app.Notification
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.service.notification.NotificationListenerService
import android.service.notification.StatusBarNotification
import com.wasl.agent.core.Extractor
import com.wasl.agent.core.RawNotification

/**
 * Reads notifications from allowlisted packages only (InstaPay by default).
 * Everything else — other apps, group summaries, ongoing notifications,
 * empty/digit-less text — is dropped on-device and never queued or sent.
 * No SMS access, no accessibility service.
 */
class WaslNotificationListener : NotificationListenerService() {

    override fun onListenerConnected() {
        super.onListenerConnected()
        Uploader.kick(this)
    }

    override fun onNotificationPosted(sbn: StatusBarNotification?) {
        if (sbn == null) return
        val store = Store(this)
        if (sbn.packageName !in store.allowlist) return
        val n = sbn.notification ?: return
        val extras = n.extras
        val raw = RawNotification(
            packageName = sbn.packageName,
            notificationKey = sbn.key ?: "",
            title = extras?.getCharSequence(Notification.EXTRA_TITLE)?.toString(),
            text = extras?.getCharSequence(Notification.EXTRA_TEXT)?.toString(),
            bigText = extras?.getCharSequence(Notification.EXTRA_BIG_TEXT)?.toString(),
            subText = extras?.getCharSequence(Notification.EXTRA_SUB_TEXT)?.toString(),
            postTimeMillis = sbn.postTime,
            isGroupSummary = (n.flags and Notification.FLAG_GROUP_SUMMARY) != 0,
            isOngoing = sbn.isOngoing,
        )
        val extracted = Extractor.extract(raw, store.allowlist) ?: return
        if (QueueDb(this).enqueue(extracted)) {
            Uploader.kick(this)
        }
    }

    override fun onNotificationRemoved(sbn: StatusBarNotification?) {
        // Removal does not retract a queued payment event; the backend
        // dedupes by content hash if the same notification is reposted.
    }
}

/** Re-schedule the persisted upload job after reboot. */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent?) {
        if (intent?.action == Intent.ACTION_BOOT_COMPLETED) {
            Uploader.schedule(context)
        }
    }
}
