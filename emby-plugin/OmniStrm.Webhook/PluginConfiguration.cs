using MediaBrowser.Model.Plugins;

namespace OmniStrm.Webhook;

public class PluginConfiguration : BasePluginConfiguration
{
    public bool Enabled { get; set; } = true;

    public string WebhookUrl { get; set; } = "http://127.0.0.1:15000/api/emby/webhook";

    public string WebhookToken { get; set; } = string.Empty;
}
