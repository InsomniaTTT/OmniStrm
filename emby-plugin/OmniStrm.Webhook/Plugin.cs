using MediaBrowser.Common.Configuration;
using MediaBrowser.Common.Plugins;
using MediaBrowser.Model.Serialization;

namespace OmniStrm.Webhook;

public class Plugin : BasePlugin<PluginConfiguration>
{
    private readonly Guid _id = new("a4e3f6c1-8d24-4b92-9f7e-3c1a9e52b701");

    public Plugin(IApplicationPaths applicationPaths, IXmlSerializer xmlSerializer)
        : base(applicationPaths, xmlSerializer)
    {
        Instance = this;
    }

    public static Plugin? Instance { get; private set; }

    public override Guid Id => _id;

    public override string Name => "OmniStrm Webhook";

    public override string Description =>
        "Send standard library.deleted webhook events to OmniStrm using Emby's public Plugin SDK.";
}
