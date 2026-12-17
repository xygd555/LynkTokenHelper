using System;
using System.ComponentModel;
using System.Diagnostics;
using System.IO;
using System.IO.Compression;
using System.Reflection;
using System.Security.Cryptography;
using System.Text;
using System.Text.RegularExpressions;
using System.Threading;
using System.Threading.Tasks;
using System.Web.Script.Serialization;

namespace LynkSignTokenHelper
{
    public sealed class CoreClient : ICoreClient
    {
        private readonly string directory;
        private readonly bool restoreOnly;
        private readonly object writeLock = new object();
        private readonly JavaScriptSerializer serializer = new JavaScriptSerializer { MaxJsonLength = 16 * 1024 * 1024 };
        private Process process;
        private StreamWriter pipeWriter;
        private long sequence;
        private bool ended, disposed;
        public event Action<CoreSnapshot> Updated;
        public event Action<string> Faulted;
        public event Action Closed;

        public CoreClient(string directory, bool restoreOnly = false)
        {
            this.directory = directory;
            this.restoreOnly = restoreOnly;
        }
        public void Start()
        {
            Task.Run(() =>
            {
                try
                {
                    string executable = ExtractCore();
                    if (Volatile.Read(ref disposed)) return;
                    process = new Process
                    {
                        StartInfo = new ProcessStartInfo(executable, "--stdio --data-dir " + Quote(directory) + (restoreOnly ? " --restore-proxy" : ""))
                        {
                            UseShellExecute = false,
                            CreateNoWindow = true,
                            WindowStyle = ProcessWindowStyle.Hidden,
                            RedirectStandardInput = true,
                            RedirectStandardOutput = true,
                            RedirectStandardError = true,
                            StandardOutputEncoding = Encoding.UTF8,
                            StandardErrorEncoding = Encoding.UTF8,
                            WorkingDirectory = Path.GetDirectoryName(executable)
                        }
                    };
                    lock (writeLock)
                    {
                        if (disposed) return;
                        StartProcess(process);
                        pipeWriter = new StreamWriter(process.StandardInput.BaseStream, new UTF8Encoding(false)) { AutoFlush = true };
                    }
                    // Never write pipe contents or native error output to disk.
                    StreamReader errors = process.StandardError;
                    Task.Run(() => { try { errors.ReadToEnd(); } catch (IOException) { } catch (ObjectDisposedException) { } });
                    string line;
                    var readerSerializer = new JavaScriptSerializer { MaxJsonLength = 16 * 1024 * 1024 };
                    while ((line = process.StandardOutput.ReadLine()) != null)
                    {
                        if (Volatile.Read(ref disposed)) continue;
                        CoreSnapshot snapshot = readerSerializer.Deserialize<CoreSnapshot>(line);
                        if (snapshot.type == "closed") { ended = true; Closed?.Invoke(); }
                        else if (snapshot.type == "fatal") { ended = true; Faulted?.Invoke(snapshot.error); }
                        else if (snapshot.type == "snapshot" && snapshot.protocol == 1) Updated?.Invoke(snapshot);
                        else throw new InvalidDataException();
                    }
                    process.WaitForExit();
                    if (!ended && !disposed) Faulted?.Invoke("抓包内核已退出，请重新打开工具。启动时会检查代理恢复。");
                }
                catch (Exception error)
                {
                    if (!ended && !disposed)
                    {
                        string stage = process == null ? "准备" : pipeWriter == null ? "启动" : "连接";
                        string detail = string.IsNullOrWhiteSpace(error.Message) ? error.GetType().Name : error.Message;
                        Faulted?.Invoke("无法" + stage + "抓包内核：" + detail + "\n请重试；若反复出现，请检查状态目录权限或安全软件拦截。");
                    }
                }
                finally
                {
                    lock (writeLock)
                    {
                        try { pipeWriter?.Close(); } catch (IOException) { }
                        pipeWriter = null;
                    }
                    process?.Dispose();
                }
            });
        }
        internal string ExtractCore()
        {
            string hash = BuildInfo.CoreSha256;
            string cache = Path.Combine(directory, "runtime");
            Directory.CreateDirectory(cache);
            string executable = Path.Combine(cache, "core-" + hash.Substring(0, 16) + ".exe");
            if (ValidCore(executable, hash)) { CleanCoreCache(cache, executable); return executable; }
            byte[] data;
            using (Stream resource = Assembly.GetExecutingAssembly().GetManifestResourceStream("LynkSignTokenHelper.Core.exe.gz"))
            using (var compressed = new GZipStream(resource, CompressionMode.Decompress))
            using (var bytes = new MemoryStream()) { compressed.CopyTo(bytes); data = bytes.ToArray(); }
            using (var sha = SHA256.Create())
                if (BitConverter.ToString(sha.ComputeHash(data)).Replace("-", "").ToLowerInvariant() != hash)
                    throw new InvalidDataException("内嵌抓包内核校验失败。");
            string temporary = executable + "." + Guid.NewGuid().ToString("N") + ".tmp";
            var retry = Stopwatch.StartNew();
            try
            {
                File.WriteAllBytes(temporary, data);
                while (true)
                {
                    // Another instance may have installed the same verified core already.
                    if (ValidCore(executable, hash)) break;
                    try
                    {
                        // Replace atomically; deleting first leaves a gap for concurrent readers.
                        if (File.Exists(executable)) File.Replace(temporary, executable, null);
                        else File.Move(temporary, executable);
                        break;
                    }
                    catch (Exception error) when (IsTransientFileError(error))
                    {
                        if (!RetryFileOperation(retry)) throw;
                    }
                }
            }
            finally
            {
                try { if (File.Exists(temporary)) File.Delete(temporary); }
                catch (IOException) { }
                catch (UnauthorizedAccessException) { }
            }
            CleanCoreCache(cache, executable);
            return executable;
        }
        private static bool ValidCore(string executable, string hash)
        {
            var retry = Stopwatch.StartNew();
            while (true)
            {
                try
                {
                    if (!File.Exists(executable)) return false;
                    using (var sha = SHA256.Create())
                    using (var file = File.OpenRead(executable))
                        return BitConverter.ToString(sha.ComputeHash(file)).Replace("-", "").ToLowerInvariant() == hash;
                }
                catch (Exception error) when (IsTransientFileError(error))
                {
                    if (!RetryFileOperation(retry)) throw;
                }
            }
        }
        private static bool IsTransientFileError(Exception error) => error is IOException || error is UnauthorizedAccessException;
        private static bool RetryFileOperation(Stopwatch retry)
        {
            if (retry.Elapsed >= TimeSpan.FromSeconds(3)) return false;
            Thread.Sleep(75);
            return true;
        }
        private static void StartProcess(Process core)
        {
            var retry = Stopwatch.StartNew();
            while (true)
            {
                try
                {
                    if (!core.Start()) throw new InvalidOperationException("未能创建抓包内核进程。");
                    return;
                }
                catch (Exception error) when (error is IOException || error is Win32Exception)
                {
                    var native = error as Win32Exception;
                    if (native != null && native.NativeErrorCode != 2 && native.NativeErrorCode != 5 && native.NativeErrorCode != 32 && native.NativeErrorCode != 33) throw;
                    if (!RetryFileOperation(retry)) throw;
                }
            }
        }
        private static void CleanCoreCache(string cache, string current)
        {
            try
            {
                foreach (string file in Directory.EnumerateFiles(cache, "core-*.exe", SearchOption.TopDirectoryOnly))
                {
                    string name = Path.GetFileName(file);
                    if (string.Equals(name, Path.GetFileName(current), StringComparison.OrdinalIgnoreCase) ||
                        !Regex.IsMatch(name, @"\Acore-[a-f0-9]{16}\.exe\z", RegexOptions.CultureInvariant)) continue;
                    try { File.Delete(file); }
                    catch (IOException) { }
                    catch (UnauthorizedAccessException) { }
                }
            }
            catch (IOException) { }
            catch (UnauthorizedAccessException) { }
        }
        internal static string Quote(string value)
        {
            // Windows command-line quoting, including trailing backslashes.
            var result = new StringBuilder("\"");
            int slashes = 0;
            foreach (char character in value)
            {
                if (character == '\\') { slashes++; continue; }
                if (character == '"') result.Append('\\', slashes * 2 + 1);
                else result.Append('\\', slashes);
                slashes = 0;
                result.Append(character);
            }
            return result.Append('\\', slashes * 2).Append('"').ToString();
        }
        private void Send(object request)
        {
            lock (writeLock)
            {
                if (disposed || process == null || pipeWriter == null || process.HasExited) throw new IOException();
                pipeWriter.WriteLine(serializer.Serialize(request));
            }
        }
        public long Command(string action, object input = null)
        {
            long id = Interlocked.Increment(ref sequence);
            Send(new { type = "command", id, action, input });
            return id;
        }
        public void Select(int index) { Send(new { type = "select", selected = index }); }
        public void Close() { Send(new { type = "close" }); }
        public void Dispose()
        {
            // Closing stdin also restores the proxy if the desktop exits unexpectedly.
            lock (writeLock)
            {
                disposed = true;
                if (pipeWriter == null) return;
                try { pipeWriter.Close(); } catch (InvalidOperationException) { } catch (IOException) { }
            }
        }
    }
}
