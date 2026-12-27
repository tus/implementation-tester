import io.tus.java.client.*;
import java.io.*;
import java.net.URL;
import java.net.URLDecoder;
import java.util.*;

/** Uses tus-java-client like its README: TusExecutor, resumeOrCreateUpload, uploadChunk in a loop, finish. */
public class Client {
    static TusUploader uploader;

    public static void main(String[] args) throws Exception {
        for (String name : new String[] {"TERMINATE", "CREATION_WITH_UPLOAD", "DEFER_LENGTH", "PARALLEL"}) {
            if (!env(name).isEmpty()) { // see the README of the tester
                System.out.println("unsupported");
                return;
            }
        }
        final TusClient client = new TusClient();
        client.setUploadCreationURL(new URL(env("ENDPOINT")));
        final TusUpload upload = new TusUpload(new File(env("FILE")));
        Map<String, String> metadata = new LinkedHashMap<>();
        for (String pair : env("METADATA").split("&")) {
            String[] parts = pair.split("=", 2);
            if (parts.length == 2) {
                metadata.put(URLDecoder.decode(parts[0], "UTF-8"), URLDecoder.decode(parts[1], "UTF-8"));
            }
        }
        upload.setMetadata(metadata);
        TusURLStore store = env("STORE").isEmpty() ? new TusURLMemoryStore() : new FileStore(new File(env("STORE")));
        if (!env("UPLOAD_URL").isEmpty()) {
            store.set(upload.getFingerprint(), new URL(env("UPLOAD_URL")));
        }
        client.enableResuming(store);

        TusExecutor executor = new TusExecutor() {
            @Override
            protected void makeAttempt() throws ProtocolException, IOException {
                uploader = client.resumeOrCreateUpload(upload);
                if (!env("REQUEST_SIZE").isEmpty()) {
                    uploader.setRequestPayloadSize(Integer.parseInt(env("REQUEST_SIZE")));
                }
                while (uploader.uploadChunk() > -1) { }
                uploader.finish();
            }
        };
        executor.setDelays(Arrays.stream(env("RETRY_DELAYS").split(","))
            .filter(delay -> !delay.isEmpty()).mapToInt(Integer::parseInt).toArray());
        boolean finished = false;
        try {
            finished = executor.makeAttempts();
        } catch (ProtocolException | IOException e) { // anything else is no report, and ends the program
            e.printStackTrace();
        }
        System.out.println(finished ? "success " + uploader.getUploadURL() : "error");
    }

    static String env(String name) { return System.getenv(name); }

    /** Keeps URLs between two runs. */
    static class FileStore implements TusURLStore {
        final File file;
        final Properties urls = new Properties();

        FileStore(File file) throws IOException {
            this.file = file;
            if (file.exists()) {
                try (InputStream in = new FileInputStream(file)) { urls.load(in); }
            }
        }

        public void set(String fingerprint, URL url) { urls.setProperty(fingerprint, url.toString()); save(); }

        public void remove(String fingerprint) { urls.remove(fingerprint); save(); }

        public URL get(String fingerprint) {
            try {
                String url = urls.getProperty(fingerprint);
                return url == null ? null : new URL(url);
            } catch (IOException e) {
                throw new UncheckedIOException(e);
            }
        }

        void save() {
            try (OutputStream out = new FileOutputStream(file)) {
                urls.store(out, null);
            } catch (IOException e) {
                throw new UncheckedIOException(e);
            }
        }
    }
}
