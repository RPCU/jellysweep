using MediaBrowser.Common.Configuration;
using MediaBrowser.Common.Plugins;
using MediaBrowser.Controller;
using MediaBrowser.Controller.Plugins;
using MediaBrowser.Model.Plugins;
using MediaBrowser.Model.Serialization;
using Microsoft.AspNetCore.Hosting;
using Microsoft.Extensions.DependencyInjection;

namespace JellysweepButton;

/// <summary>Nothing to set: the address and key come from the environment.</summary>
public class Configuration : BasePluginConfiguration;

/// <summary>Lets people ask Jellysweep to delete a title from its page in Jellyfin.</summary>
public class Plugin(IApplicationPaths paths, IXmlSerializer xml) : BasePlugin<Configuration>(paths, xml)
{
    /// <inheritdoc />
    public override string Name => "Jellysweep Button";

    /// <inheritdoc />
    public override Guid Id => new("b1d6a0f4-93c1-4f0e-8a57-0c4f7d2e9a35");
}

/// <summary>Adds the button to Jellyfin's web page.</summary>
public class Registrator : IPluginServiceRegistrator
{
    /// <inheritdoc />
    public void RegisterServices(IServiceCollection serviceCollection, IServerApplicationHost applicationHost)
        => serviceCollection.AddSingleton<IStartupFilter, PageButton>();
}
