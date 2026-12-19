package dev.herdr.mobile

import dev.herdr.mobile.net.CompanionClient
import dev.herdr.mobile.net.ServerFrame
import kotlinx.coroutines.*
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.onSubscription
import kotlinx.coroutines.runBlocking
import okhttp3.*
import okhttp3.mockwebserver.*
import org.junit.After
import org.junit.Assert.*
import org.junit.Test

class CompanionClientTest {
    // A per-test OkHttpClient the test owns, so teardown can forcibly release it.
    // CompanionClient's default ctor makes its own (unreachable) client; injecting
    // one lets @After evict the connection pool and shut the dispatcher BEFORE
    // MockWebServer.shutdown(). Without that, close() only starts an async graceful
    // WS close, the socket lingers, and MockWebServer blocks 5s waiting for its
    // reader task then throws "Gave up waiting for queue to shut down".
    private val http = OkHttpClient()
    private lateinit var server: MockWebServer
    private lateinit var client: CompanionClient

    @After fun teardown() {
        // Order matters: stop the client (graceful close + no reconnect), then FORCE
        // the WebSocket's underlying call shut (cancelAll) so the socket closes now —
        // graceful ws.close() alone depends on thread scheduling that, under
        // cross-test load, loses to MockWebServer.shutdown()'s 5s per-queue wait.
        // evictAll only closes idle pooled connections, not an active WebSocket.
        if (::client.isInitialized) client.close()
        http.dispatcher.cancelAll()
        http.dispatcher.executorService.shutdown()
        http.connectionPool.evictAll()
        if (::server.isInitialized) server.shutdownQuietly()
    }

    @Test fun receivesWelcomeAndPanes() = runBlocking {
        server = MockWebServer()
        server.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                webSocket.send("""{"t":"welcome","herdrVersion":"0.7.1","herdrProtocol":14}""")
                webSocket.send("""{"t":"panes","panes":[]}""")
            }
        }))
        server.start()
        client = CompanionClient(http)
        // Thread-safe: appended on Dispatchers.Default by the collector while the
        // runBlocking thread iterates it in the withTimeout poll below — a plain
        // mutableListOf races (ConcurrentModificationException under load).
        val collected = java.util.concurrent.CopyOnWriteArrayList<ServerFrame>()
        val job = launch(Dispatchers.Default) { client.frames.collect { collected.add(it) } }
        client.connect(server.url("/").toString().replace("http", "ws"))
        withTimeout(3000) {
            while (collected.none { it is ServerFrame.Panes }) delay(20)
        }
        assertTrue(collected.any { it is ServerFrame.Welcome })
        assertTrue(collected.any { it is ServerFrame.Panes })
        job.cancel()
    }

    @Test fun reconnectsAfterServerClose() = runBlocking {
        server = MockWebServer()
        // first connection: open then immediately close from the server side
        server.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                webSocket.close(1000, "bye")
            }
        }))
        // second connection (after the client auto-reconnects): stays open, sends welcome
        server.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
            override fun onOpen(webSocket: WebSocket, response: Response) {
                webSocket.send("""{"t":"welcome"}""")
            }
        }))
        server.start()
        client = CompanionClient(http)
        // Thread-safe: appended on Dispatchers.Default by the collector while the
        // runBlocking thread iterates it in the withTimeout poll below — a plain
        // mutableListOf races (ConcurrentModificationException under load).
        val collected = java.util.concurrent.CopyOnWriteArrayList<ServerFrame>()
        val job = launch(Dispatchers.Default) { client.frames.collect { collected.add(it) } }
        client.connect(server.url("/").toString().replace("http", "ws"))
        // welcome only arrives on the SECOND connection, so seeing it proves reconnect
        withTimeout(8000) {
            while (collected.none { it is ServerFrame.Welcome }) delay(50)
        }
        assertTrue(collected.any { it is ServerFrame.Welcome })
        job.cancel()
    }

    @Test fun closeImpactReturnsSiblings() = runBlocking {
        server = MockWebServer()
        server.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
            override fun onMessage(webSocket: WebSocket, text: String) {
                if (!text.contains("\"reqId\"")) return
                val reqId = Regex("\"reqId\":\"([^\"]+)\"").find(text)!!.groupValues[1]
                if (text.contains("\"close_impact\"")) {
                    webSocket.send("""{"t":"close_impact","reqId":"$reqId","workspaceId":"w1","alsoCloses":[{"workspaceId":"w2","label":"ops"}]}""")
                }
            }
        }))
        server.start()
        client = CompanionClient(http)
        client.connect(server.url("/").toString().replace("http", "ws"))
        val result = withTimeout(3000) { client.closeImpact("w1") }
        assertEquals(1, result.size)
        assertEquals("ops", result.single().label)
    }

    // A terminal the companion opens after the caller stopped waiting (left the
    // screen, or the 8 s timeout) has no owner: the client must close it, or it
    // holds one of the companion's per-connection terminal slots until reconnect.
    @Test fun closesATerminalThatOpensAfterTheCallerGaveUp() = runBlocking {
        val openSeen = CompletableDeferred<WebSocket>()
        var openReqId = ""
        val closed = CompletableDeferred<String>()
        server = MockWebServer()
        server.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
            override fun onMessage(webSocket: WebSocket, text: String) {
                if (text.contains("\"term_open\"")) {
                    openReqId = Regex("\"reqId\":\"([^\"]+)\"").find(text)!!.groupValues[1]
                    openSeen.complete(webSocket) // no reply yet
                }
                if (text.contains("\"term_close\"")) {
                    closed.complete(Regex("\"termId\":\"([^\"]+)\"").find(text)!!.groupValues[1])
                }
            }
        }))
        server.start()
        client = CompanionClient(http)
        client.connect(server.url("/").toString().replace("http", "ws"))
        val opening = launch(Dispatchers.Default) { client.openTerminal("t1", 80, 24) }
        val ws = withTimeout(3000) { openSeen.await() }
        opening.cancelAndJoin()
        ws.send("""{"t":"term_opened","reqId":"$openReqId","termId":"t9"}""")
        assertEquals("t9", withTimeout(3000) { closed.await() })
    }

    @Test fun keepsATerminalItsCallerReceived() = runBlocking {
        val closed = CompletableDeferred<String>()
        server = MockWebServer()
        server.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
            override fun onMessage(webSocket: WebSocket, text: String) {
                if (text.contains("\"term_open\"")) {
                    val reqId = Regex("\"reqId\":\"([^\"]+)\"").find(text)!!.groupValues[1]
                    webSocket.send("""{"t":"term_opened","reqId":"$reqId","termId":"t9"}""")
                }
                if (text.contains("\"term_close\"")) closed.complete("closed")
            }
        }))
        server.start()
        client = CompanionClient(http)
        client.connect(server.url("/").toString().replace("http", "ws"))
        assertEquals("t9", withTimeout(3000) { client.openTerminal("t1", 80, 24) })
        delay(300)
        assertFalse(closed.isCompleted)
    }

    @Test fun sendAnswerSucceedsAndThrowsTheErrorCode() = runBlocking {
        server = MockWebServer()
        server.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
            override fun onMessage(webSocket: WebSocket, text: String) {
                if (!text.contains("\"chat_answer\"")) return
                val reqId = Regex("\"reqId\":\"([^\"]+)\"").find(text)!!.groupValues[1]
                if (text.contains("\"toolUseId\":\"ok\"")) webSocket.send("""{"t":"chat_answer_result","reqId":"$reqId","ok":true}""")
                else webSocket.send("""{"t":"chat_answer_result","reqId":"$reqId","ok":false,"error":"no_question"}""")
            }
        }))
        server.start()
        client = CompanionClient(http)
        client.connect(server.url("/").toString().replace("http", "ws"))
        withTimeout(3000) { client.sendAnswer("p", "ok", mapOf("Q" to "A")) }
        val err = runCatching { withTimeout(3000) { client.sendAnswer("p", "gone", mapOf("Q" to "A")) } }.exceptionOrNull()
        assertEquals("no_question", err?.message)
    }

    @Test fun imageFramesBypassTheReplayedFrameFlow() = runBlocking {
        server = MockWebServer()
        server.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
            override fun onMessage(webSocket: WebSocket, text: String) {
                if (!text.contains("\"chat_image\"")) return
                webSocket.send("""{"t":"chat_image_data","paneId":"p","id":"u#0","mediaType":"image/png","data":"aGk="}""")
                webSocket.send("""{"t":"welcome"}""")
            }
        }))
        server.start()
        client = CompanionClient(http)
        val frames = java.util.concurrent.CopyOnWriteArrayList<ServerFrame>()
        val images = java.util.concurrent.CopyOnWriteArrayList<ServerFrame>()
        val sub1 = CompletableDeferred<Unit>()
        val sub2 = CompletableDeferred<Unit>()
        val j1 = launch(Dispatchers.Default) { client.frames.onSubscription { sub1.complete(Unit) }.collect { frames.add(it) } }
        val j2 = launch(Dispatchers.Default) { client.images.onSubscription { sub2.complete(Unit) }.collect { images.add(it) } }
        withTimeout(3000) { sub1.await(); sub2.await() }
        client.connect(server.url("/").toString().replace("http", "ws"))
        withTimeout(3000) { while (!client.connected.value) delay(20) }
        client.send(dev.herdr.mobile.net.ClientMsg.chatImage("p", "u#0"))
        withTimeout(3000) { while (frames.none { it is ServerFrame.Welcome } || images.isEmpty()) delay(20) }
        assertEquals("u#0", (images.single() as ServerFrame.ChatImageData).id)
        assertTrue(frames.none { it is ServerFrame.ChatImageData })
        j1.cancel(); j2.cancel()
    }

    @Test fun closeImpactReturnsEmptyOnError() = runBlocking {
        server = MockWebServer()
        server.enqueue(MockResponse().withWebSocketUpgrade(object : WebSocketListener() {
            override fun onMessage(webSocket: WebSocket, text: String) {
                if (!text.contains("\"reqId\"")) return
                val reqId = Regex("\"reqId\":\"([^\"]+)\"").find(text)!!.groupValues[1]
                if (text.contains("\"close_impact\"")) {
                    webSocket.send("""{"t":"error","reqId":"$reqId","code":"close_impact_failed","message":"boom"}""")
                }
            }
        }))
        server.start()
        client = CompanionClient(http)
        client.connect(server.url("/").toString().replace("http", "ws"))
        val result = withTimeout(3000) { client.closeImpact("w1") }
        assertTrue(result.isEmpty())
    }

    @Test fun keepsRetryingWhenAnAttemptFailsBeforeTheReconnectJobEnds() {
        // A dispatcher that runs calls inline makes each attempt fail inside the
        // reconnect job that started it — the window a throttled, backgrounded
        // phone hits when a blocked network refuses the connect instantly.
        val inline = object : java.util.concurrent.AbstractExecutorService() {
            override fun execute(command: Runnable) = command.run()
            override fun shutdown() {}
            override fun shutdownNow(): MutableList<Runnable> = mutableListOf()
            override fun isShutdown() = false
            override fun isTerminated() = false
            override fun awaitTermination(timeout: Long, unit: java.util.concurrent.TimeUnit) = true
        }
        val attempts = java.util.concurrent.atomic.AtomicInteger()
        val failing = OkHttpClient.Builder()
            .dispatcher(okhttp3.Dispatcher(inline))
            .addInterceptor { attempts.incrementAndGet(); throw java.io.IOException("network blocked") }
            .build()
        client = CompanionClient(failing)
        client.connect("ws://127.0.0.1:1/")
        Thread.sleep(3500) // attempts at 0s, 1s and 3s
        assertTrue("only ${attempts.get()} attempt(s)", attempts.get() >= 3)
    }
}
