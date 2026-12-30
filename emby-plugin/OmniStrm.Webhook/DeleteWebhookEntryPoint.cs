using System.Net.Http;
using System.Text;
using System.Text.Json;
using MediaBrowser.Controller.Entities;
using MediaBrowser.Controller.Entities.TV;
using MediaBrowser.Controller.Library;
using MediaBrowser.Controller.Plugins;
using MediaBrowser.Model.Logging;

namespace OmniStrm.Webhook;

public sealed class DeleteWebhookEntryPoint : IServerEntryPoint
{
    private static readonly HttpClient SharedHttp = new()
    {
        Timeout = TimeSpan.FromSeconds(10),
    };

    private static readonly HashSet<string> SupportedTypes = new(StringComparer.OrdinalIgnoreCase)
    {
        "Movie",
        "Episode",
        "Video",
        "Series",
        "Season",
        "Folder",
    };

    private readonly ILibraryManager _libraryManager;
    private readonly ILogger _logger;

    public DeleteWebhookEntryPoint(ILibraryManager libraryManager, ILogManager logManager)
    {
        _libraryManager = libraryManager;
        _logger = logManager.GetLogger(nameof(DeleteWebhookEntryPoint));
    }

    public void Run()
    {
        _libraryManager.ItemRemoved += OnItemRemoved;
        var cfg = Plugin.Instance?.Configuration;
        _logger.Info(
            "OmniStrm.Webhook initialized (enabled={0}, urlConfigured={1}, tokenConfigured={2})",
            cfg?.Enabled ?? false,
            !string.IsNullOrWhiteSpace(cfg?.WebhookUrl),
            !string.IsNullOrWhiteSpace(cfg?.WebhookToken));
    }

    public void Dispose()
    {
        _libraryManager.ItemRemoved -= OnItemRemoved;
    }

    private void OnItemRemoved(object? sender, ItemChangeEventArgs e)
    {
        try
        {
            var cfg = Plugin.Instance?.Configuration;
            if (cfg is null || !cfg.Enabled)
            {
                return;
            }
            if (string.IsNullOrWhiteSpace(cfg.WebhookUrl) || string.IsNullOrWhiteSpace(cfg.WebhookToken))
            {
                return;
            }

            var item = e?.Item;
            if (item is null || string.IsNullOrWhiteSpace(item.Path))
            {
                return;
            }

            var itemType = item.GetType().Name;
            var isStrm = item.Path.EndsWith(".strm", StringComparison.OrdinalIgnoreCase);
            if (!isStrm && !SupportedTypes.Contains(itemType))
            {
                return;
            }

            var seriesName = item is Episode ep ? ep.SeriesName : string.Empty;
            var payload = new
            {
                Event = "library.deleted",
                Source = "OmniStrm.Webhook",
                Item = new
                {
                    Id = item.InternalId.ToString(),
                    Name = item.Name ?? string.Empty,
                    Path = item.Path,
                    Type = itemType,
                    SeriesName = seriesName ?? string.Empty,
                },
            };

            var url = cfg.WebhookUrl.Trim();
            var token = cfg.WebhookToken.Trim();
            _ = Task.Run(() => PostWebhookAsync(url, token, payload));
        }
        catch (Exception ex)
        {
            _logger.Warn("OmniStrm.Webhook OnItemRemoved error: {0}", ex.Message);
        }
    }

    private async Task PostWebhookAsync(string url, string token, object payload)
    {
        try
        {
            var json = JsonSerializer.Serialize(payload);
            using var req = new HttpRequestMessage(HttpMethod.Post, url);
            req.Headers.TryAddWithoutValidation("X-Webhook-Token", token);
            req.Content = new StringContent(json, Encoding.UTF8, "application/json");

            using var resp = await SharedHttp.SendAsync(req).ConfigureAwait(false);
            var body = await resp.Content.ReadAsStringAsync().ConfigureAwait(false);
            if (!resp.IsSuccessStatusCode)
            {
                _logger.Warn("OmniStrm.Webhook POST failed ({0}): {1}", (int)resp.StatusCode, body);
            }
            else
            {
                _logger.Info("OmniStrm.Webhook POST ok ({0}): {1}", (int)resp.StatusCode, body);
            }
        }
        catch (Exception ex)
        {
            _logger.Warn("OmniStrm.Webhook POST exception: {0}", ex.Message);
        }
    }
}
