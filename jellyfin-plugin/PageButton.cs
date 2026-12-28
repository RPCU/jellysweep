using System.Globalization;
using System.Net;
using System.Net.Http.Json;
using System.Reflection;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using System.Text.Json.Serialization;
using MediaBrowser.Controller.Library;
using MediaBrowser.Model.Entities;
using MediaBrowser.Controller.Entities;
using MediaBrowser.Controller.Entities.Movies;
using MediaBrowser.Controller.Entities.TV;
using Jellyfin.Data;
using Jellyfin.Database.Implementations.Enums;
using Microsoft.AspNetCore.Authorization;
using Microsoft.AspNetCore.Builder;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Http;
using Microsoft.AspNetCore.Mvc;

namespace JellysweepButton;

/// <summary>
/// Adds button.js to Jellyfin's web page. Jellyfin has no way for a plugin to do
/// that, so the page is changed on its way out; the files stay as they are.
/// </summary>
public sealed class PageButton : IStartupFilter
{
    /// <summary>Jellysweep's address. Without it there is no button.</summary>
    internal static readonly string Address = (Environment.GetEnvironmentVariable("JELLYSWEEP_URL") ?? string.Empty).Trim().TrimEnd('/');

    internal static readonly byte[] Script = Read();

    private static readonly byte[] Tag = Encoding.UTF8.GetBytes(
        $"<script defer src=\"../JellysweepButton/button.js?v={Convert.ToHexString(SHA256.HashData(Script))[..12]}\"></script>");

    private static byte[] Read()
    {
        using var from = Assembly.GetExecutingAssembly().GetManifestResourceStream("button.js")!;
        using var to = new MemoryStream();
        from.CopyTo(to);
        return to.ToArray();
    }

    /// <inheritdoc />
    public Action<IApplicationBuilder> Configure(Action<IApplicationBuilder> next) => app =>
    {
        if (Address.Length > 0)
        {
            app.Use(Add);
        }

        next(app);
    };

    private static async Task Add(HttpContext http, RequestDelegate next)
    {
        var path = http.Request.Path.Value ?? string.Empty;
        if (!HttpMethods.IsGet(http.Request.Method)
            || !(path.EndsWith("/web/", StringComparison.OrdinalIgnoreCase) || path.EndsWith("/web/index.html", StringComparison.OrdinalIgnoreCase)))
        {
            await next(http).ConfigureAwait(false);
            return;
        }

        // The whole page, as it is.
        foreach (var h in new[] { "Accept-Encoding", "If-None-Match", "If-Modified-Since", "Range" })
        {
            http.Request.Headers.Remove(h);
        }

        var real = http.Response.Body;
        using var page = new MemoryStream();
        http.Response.Body = page;
        try
        {
            await next(http).ConfigureAwait(false);
        }
        finally
        {
            http.Response.Body = real;
        }

        var bytes = page.ToArray();
        var at = http.Response.StatusCode == StatusCodes.Status200OK && http.Response.ContentType?.StartsWith("text/html", StringComparison.OrdinalIgnoreCase) == true
            ? bytes.AsSpan().LastIndexOf("</body>"u8)
            : -1;
        if (at >= 0)
        {
            bytes = [.. bytes.AsSpan(0, at), .. Tag, .. bytes.AsSpan(at)];
            http.Response.Headers.Remove("ETag");
            http.Response.Headers.Remove("Last-Modified");
            http.Response.Headers.CacheControl = "no-cache";
        }

        if (bytes.Length > 0)
        {
            http.Response.ContentLength = bytes.Length;
            await real.WriteAsync(bytes, http.RequestAborted).ConfigureAwait(false);
        }
    }
}

/// <summary>For the button: whoever is signed in to Jellyfin, for themselves only.</summary>
[ApiController]
[ApiExplorerSettings(IgnoreApi = true)]
[Route("JellysweepButton")]
public class ButtonController(ILibraryManager library, IUserManager users) : ControllerBase
{
    private static readonly HttpClient Http = new(new SocketsHttpHandler { AllowAutoRedirect = false, PooledConnectionLifetime = TimeSpan.FromMinutes(5) }) { Timeout = TimeSpan.FromSeconds(30) };

    private static readonly string Key = (Environment.GetEnvironmentVariable("JELLYSWEEP_API_KEY") ?? string.Empty).Trim();

    private sealed record Asked(
        [property: JsonPropertyName("username")] string Username,
        [property: JsonPropertyName("is_admin")] bool IsAdmin);

    /// <summary>The script.</summary>
    [HttpGet("button.js")]
    [AllowAnonymous]
    public ActionResult Script()
    {
        Response.Headers.CacheControl = "public, max-age=31536000, immutable";
        return File(PageButton.Script, "text/javascript; charset=utf-8");
    }

    /// <summary>What is planned for a title, and the answer to their own request. Only for a film or show of this server.</summary>
    [HttpGet("Items/{id:guid}")]
    [Authorize]
    public async Task<ActionResult> Look(Guid id, CancellationToken stop)
        => Find(id) is not { } user ? NotFound() : await Ask(HttpMethod.Get, $"{id:N}?username={Uri.EscapeDataString(user.Username)}", null, stop).ConfigureAwait(false);

    private sealed record Going(
        [property: JsonPropertyName("id")] string Id,
        [property: JsonPropertyName("deleteAt")] DateTime DeleteAt,
        [property: JsonPropertyName("unkeepable")] bool Unkeepable,
        [property: JsonPropertyName("keepRequested")] bool KeepRequested);

    private sealed record Titles([property: JsonPropertyName("titles")] List<Going> List);

    /// <summary>What leaves within two weeks, of what this person can see.</summary>
    [HttpGet("Leaving")]
    [Authorize]
    public async Task<ActionResult> Leaving(CancellationToken stop)
    {
        if (await Send(HttpMethod.Get, "leaving", null, stop).ConfigureAwait(false) is not { } text)
        {
            return StatusCode(StatusCodes.Status502BadGateway);
        }

        var found = new List<object>();
        foreach (var x in JsonSerializer.Deserialize<Titles>(text)?.List ?? [])
        {
            if (found.Count < 24 && Guid.TryParse(x.Id, out var id) && Find(id) is { } user && library.GetItemById<BaseItem>(id, user) is { } item)
            {
                found.Add(new { id = item.Id.ToString("N"), name = item.Name, show = item is Series, picture = item.HasImage(ImageType.Primary), x.DeleteAt, x.Unkeepable, x.KeepRequested });
            }
        }

        return new JsonResult(found, new JsonSerializerOptions { PropertyNamingPolicy = JsonNamingPolicy.CamelCase });
    }

    /// <summary>Asks for a title's deletion.</summary>
    [HttpPost("Items/{id:guid}/RequestDeletion")]
    [Authorize]
    public Task<ActionResult> RequestDeletion(Guid id, CancellationToken stop) => Send(id, "request-delete", stop);

    /// <summary>Asks to keep a title.</summary>
    [HttpPost("Items/{id:guid}/RequestKeep")]
    [Authorize]
    public Task<ActionResult> RequestKeep(Guid id, [FromQuery] bool forever, CancellationToken stop) => Send(id, forever ? "request-keep?forever=1" : "request-keep", stop);

    private async Task<ActionResult> Send(Guid id, string what, CancellationToken stop)
    {
        if (Find(id) is not { } user)
        {
            return NotFound(new { error = "Jellysweep doesn't look after this title." });
        }

        var asked = new Asked(user.Username, user.HasPermission(PermissionKind.IsAdministrator));
        return await Ask(HttpMethod.Post, $"{id:N}/{what}", asked, stop).ConfigureAwait(false);
    }

    private async Task<ActionResult> Ask(HttpMethod method, string path, Asked? asked, CancellationToken stop)
    {
        return await Send(method, $"library/{path}", asked, stop, true).ConfigureAwait(false) is { } text
            ? new ContentResult { StatusCode = Response.StatusCode, ContentType = "application/json", Content = text }
            : StatusCode(StatusCodes.Status502BadGateway, new { error = "Jellysweep didn't answer. Try again." });
    }

    // What Jellysweep says, or nothing. With pass, its status becomes ours.
    private async Task<string?> Send(HttpMethod method, string path, Asked? asked, CancellationToken stop, bool pass = false)
    {
        using var request = new HttpRequestMessage(method, $"{PageButton.Address}/plugin/{path}");
        if (asked is not null)
        {
            request.Content = JsonContent.Create(asked);
        }

        request.Headers.Add("X-API-Key", Key);
        try
        {
            using var answer = await Http.SendAsync(request, stop).ConfigureAwait(false);
            if ((answer.StatusCode is HttpStatusCode.OK || (pass && answer.StatusCode is HttpStatusCode.Conflict or HttpStatusCode.NotFound))
                && answer.Content.Headers.ContentType?.MediaType == "application/json")
            {
                if (pass)
                {
                    Response.StatusCode = (int)answer.StatusCode;
                }

                return await answer.Content.ReadAsStringAsync(stop).ConfigureAwait(false);
            }
        }
        catch (Exception e) when (e is HttpRequestException || (e is TaskCanceledException && !stop.IsCancellationRequested))
        {
            // said by who asks
        }

        return null;
    }

    private Jellyfin.Database.Implementations.Entities.User? Find(Guid id)
        => PageButton.Address.Length > 0 && Key.Length > 0
            && Guid.TryParse(User.FindFirst("Jellyfin-UserId")?.Value, out var who) && who != Guid.Empty
            && users.GetUserById(who) is { } user
            && library.GetItemById<BaseItem>(id, user) is { } item && item is Movie or Series
            && item.Path is { Length: > 0 } path && !path.Contains("://", StringComparison.Ordinal) // another server's
                ? user
                : null;
}
