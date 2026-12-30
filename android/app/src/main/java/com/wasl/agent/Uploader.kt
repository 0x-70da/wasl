package com.wasl.agent

import android.app.job.JobInfo
import android.app.job.JobParameters
import android.app.job.JobScheduler
import android.app.job.JobService
import android.content.ComponentName
import android.content.Context
import com.wasl.agent.core.Backoff
import java.util.concurrent.Executors

/**
 * Drains the offline queue. Scheduling uses framework JobScheduler (persisted,
 * network constraint, exponential backoff) instead of WorkManager to keep the
 * app free of AndroidX dependencies; it survives process death and reboot.
 */
object Uploader {
    private const val JOB_ID = 1001
    private val executor = Executors.newSingleThreadExecutor()
    @Volatile private var draining = false

    fun schedule(context: Context) {
        val scheduler = context.getSystemService(JobScheduler::class.java) ?: return
        val job = JobInfo.Builder(JOB_ID, ComponentName(context, UploadJobService::class.java))
            .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
            .setPersisted(true)
            .setBackoffCriteria(30_000, JobInfo.BACKOFF_POLICY_EXPONENTIAL)
            .build()
        scheduler.schedule(job)
    }

    /** Immediate attempt (also schedules the persisted job as a safety net). */
    fun kick(context: Context) {
        schedule(context)
        val appContext = context.applicationContext
        executor.execute { drain(appContext) }
    }

    /** Returns true when the queue is empty or blocked on config. */
    @Synchronized
    fun drain(context: Context): Boolean {
        if (draining) return false
        draining = true
        try {
            val store = Store(context)
            val queue = QueueDb(context)
            if (!store.isConfigured()) {
                store.lastError = "Backend URL / API key not configured"
                return true
            }
            val api = ApiClient(store)
            api.refreshClockOffset()
            while (true) {
                val event = queue.nextDue(System.currentTimeMillis()) ?: return queue.pendingCount() == 0
                val result = try {
                    api.submitEvent(event)
                } catch (e: Exception) {
                    val next = System.currentTimeMillis() +
                        Backoff.delaySeconds(event.attempts + 1) * 1000
                    queue.markRetry(event, next, e.message ?: e.javaClass.simpleName)
                    store.lastError = "Network: ${e.message ?: e.javaClass.simpleName}"
                    schedule(context)
                    return false
                }
                when {
                    result.ok -> {
                        queue.markSent(event)
                        store.lastSentAtMillis = System.currentTimeMillis()
                        store.lastError = ""
                    }
                    Backoff.isRetryableHttp(result.status) -> {
                        val next = System.currentTimeMillis() +
                            Backoff.delaySeconds(event.attempts + 1) * 1000
                        queue.markRetry(event, next, "HTTP ${result.status}: ${result.body}")
                        store.lastError = "HTTP ${result.status} (will retry)"
                        schedule(context)
                        return false
                    }
                    else -> {
                        // Permanent rejection (bad signature, clock, validation):
                        // dead-letter so one poison event cannot block the queue.
                        queue.markDead(event, "HTTP ${result.status}: ${result.body}")
                        store.lastError = "Rejected HTTP ${result.status}: ${result.body.take(160)}"
                    }
                }
            }
        } finally {
            draining = false
        }
    }
}

class UploadJobService : JobService() {
    override fun onStartJob(params: JobParameters?): Boolean {
        Thread {
            val done = Uploader.drain(applicationContext)
            jobFinished(params, !done)
        }.start()
        return true
    }

    override fun onStopJob(params: JobParameters?): Boolean = true
}
