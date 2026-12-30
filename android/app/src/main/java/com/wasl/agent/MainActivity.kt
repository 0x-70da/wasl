package com.wasl.agent

import android.app.Activity
import android.content.ComponentName
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.os.PowerManager
import android.provider.Settings
import android.text.InputType
import android.view.ViewGroup
import android.widget.Button
import android.widget.CheckBox
import android.widget.EditText
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import android.widget.Toast
import com.wasl.agent.core.Extractor
import com.wasl.agent.core.RawNotification
import java.text.DateFormat
import java.util.Date
import java.util.concurrent.Executors

/**
 * Minimal setup/status UI (programmatic views, no AndroidX/Compose):
 * pairing, listener permission, battery guidance, queue status, test event.
 */
class MainActivity : Activity() {
    private lateinit var store: Store
    private lateinit var statusView: TextView
    private val io = Executors.newSingleThreadExecutor()

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        store = Store(this)

        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setPadding(48, 48, 48, 48)
        }
        fun label(text: String) = TextView(this).apply {
            this.text = text
            textSize = 15f
            setPadding(0, 28, 0, 8)
        }
        fun field(hint: String, value: String, password: Boolean = false) = EditText(this).apply {
            this.hint = hint
            setText(value)
            if (password) inputType = InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_PASSWORD
            layoutParams = LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT,
            )
        }
        fun button(text: String, onClick: () -> Unit) = Button(this).apply {
            this.text = text
            setOnClickListener { onClick() }
        }

        root.addView(TextView(this).apply {
            text = "Wasl Agent (وصل)"
            textSize = 24f
        })
        root.addView(TextView(this).apply {
            text = "Reads InstaPay payment notifications on this phone and sends " +
                "signed confirmations to your Wasl backend. No SMS access."
            textSize = 14f
        })

        val urlField = field("Backend URL (https://…)", store.backendUrl)
        val apiKeyField = field("Backend API key", store.apiKey(), password = true)
        val allowHttp = CheckBox(this).apply {
            text = "Allow plain http (LAN/dev testing only)"
            isChecked = store.allowInsecureHttp
        }
        val allowlistField = field(
            "Allowlisted packages (comma separated, empty = InstaPay)",
            store.allowlistConfig,
        )
        root.addView(label("Backend URL"))
        root.addView(urlField)
        root.addView(label("API key (stored encrypted, never hardcoded)"))
        root.addView(apiKeyField)
        root.addView(allowHttp)
        root.addView(label("Allowlisted source packages"))
        root.addView(allowlistField)
        root.addView(button("Save settings") {
            store.backendUrl = urlField.text.toString()
            store.setApiKey(apiKeyField.text.toString())
            store.allowInsecureHttp = allowHttp.isChecked
            store.allowlistConfig = allowlistField.text.toString()
            toast("Saved")
            refreshStatus()
        })
        root.addView(button("Pair this device (register public key)") {
            saveFields(urlField, apiKeyField, allowHttp, allowlistField)
            io.execute {
                val message = try {
                    val result = ApiClient(store).registerDevice(android.os.Build.MODEL ?: "android")
                    if (result.ok) "Paired ✓" else "Pairing failed HTTP ${result.status}: ${result.body.take(160)}"
                } catch (e: Exception) {
                    "Pairing failed: ${e.message}"
                }
                runOnUiThread { toast(message); refreshStatus() }
            }
        })

        root.addView(label("Permissions"))
        root.addView(button("Grant notification access") {
            startActivity(Intent(Settings.ACTION_NOTIFICATION_LISTENER_SETTINGS))
        })
        root.addView(button("Battery: allow unrestricted (recommended)") {
            val pm = getSystemService(PowerManager::class.java)
            if (pm?.isIgnoringBatteryOptimizations(packageName) == true) {
                toast("Already unrestricted ✓")
            } else {
                try {
                    startActivity(
                        Intent(
                            Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS,
                            Uri.parse("package:$packageName"),
                        ),
                    )
                } catch (e: Exception) {
                    startActivity(Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS))
                }
            }
        })

        root.addView(label("Status"))
        statusView = TextView(this).apply { textSize = 14f }
        root.addView(statusView)
        root.addView(button("Refresh status") { refreshStatus() })
        root.addView(button("Send queued events now") {
            Uploader.kick(this)
            toast("Upload scheduled")
        })
        root.addView(button("Send test event (synthetic)") {
            val now = System.currentTimeMillis()
            val raw = RawNotification(
                packageName = store.allowlist.first(),
                notificationKey = "test-$now",
                title = "Wasl test",
                text = "TEST synthetic notification: received EGP 1.01 (not a real payment)",
                bigText = null, subText = null,
                postTimeMillis = now, isGroupSummary = false, isOngoing = false,
            )
            val extracted = Extractor.extract(raw, store.allowlist)
            if (extracted != null && QueueDb(this).enqueue(extracted)) {
                Uploader.kick(this)
                toast("Test event queued")
            } else {
                toast("Test event was deduplicated")
            }
            refreshStatus()
        })

        setContentView(ScrollView(this).apply { addView(root) })
        Uploader.schedule(this)
    }

    override fun onResume() {
        super.onResume()
        refreshStatus()
    }

    private fun saveFields(
        url: EditText, apiKey: EditText, allowHttp: CheckBox, allowlist: EditText,
    ) {
        store.backendUrl = url.text.toString()
        store.setApiKey(apiKey.text.toString())
        store.allowInsecureHttp = allowHttp.isChecked
        store.allowlistConfig = allowlist.text.toString()
    }

    private fun refreshStatus() {
        if (!::statusView.isInitialized) return
        val queue = QueueDb(this)
        val listenerEnabled = Settings.Secure.getString(
            contentResolver, "enabled_notification_listeners",
        )?.contains(ComponentName(this, WaslNotificationListener::class.java).flattenToString()) == true
        val pm = getSystemService(PowerManager::class.java)
        val batteryOk = pm?.isIgnoringBatteryOptimizations(packageName) == true
        val lastSent = if (store.lastSentAtMillis > 0) {
            DateFormat.getDateTimeInstance().format(Date(store.lastSentAtMillis))
        } else {
            "never"
        }
        statusView.text = buildString {
            appendLine("Device ID: ${store.deviceId}")
            appendLine("Public key: ${store.publicKeyBase64()}")
            appendLine("Paired with backend: ${if (store.registered) "yes" else "no"}")
            appendLine("Notification access: ${if (listenerEnabled) "granted ✓" else "NOT granted ✗"}")
            appendLine("Battery unrestricted: ${if (batteryOk) "yes ✓" else "no (may delay uploads)"}")
            appendLine("Allowlist: ${store.allowlist.joinToString()}")
            appendLine("Queued: ${queue.pendingCount()} pending, ${queue.deadCount()} dead-letter")
            appendLine("Last sent: $lastSent")
            appendLine("Clock offset: ${store.clockOffsetSeconds}s")
            if (store.lastError.isNotEmpty()) appendLine("Last error: ${store.lastError}")
        }
    }

    private fun toast(message: String) =
        Toast.makeText(this, message, Toast.LENGTH_LONG).show()
}
