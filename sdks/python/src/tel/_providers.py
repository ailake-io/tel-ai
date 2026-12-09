from __future__ import annotations

from dataclasses import dataclass, replace


@dataclass(frozen=True)
class Provider:
    protocol: str = "openai-compatible"
    name: str = "openai-compatible"
    base_url: str = "https://api.openai.com/v1"
    api_key_env: str | None = "OPENAI_API_KEY"
    streaming: bool = True
    tool_calling: bool = True
    structured_output: bool = True
    region: str | None = None
    project: str | None = None
    location: str | None = None
    api_version: str | None = None
    fallbacks: tuple["ProviderFallback", ...] = ()

    @classmethod
    def with_fallbacks(cls, primary: "Provider", *fallbacks: "Provider | ProviderFallback") -> "Provider":
        """Try providers in order; ProviderFallback can map a provider model ID."""
        normalized = tuple(item if isinstance(item, ProviderFallback) else ProviderFallback(item) for item in fallbacks)
        if any(fallback.provider.fallbacks for fallback in normalized):
            raise ValueError("nested provider fallbacks are not supported")
        return replace(primary, fallbacks=(*primary.fallbacks, *normalized))

    @classmethod
    def openai_compatible(
        cls,
        base_url: str,
        *,
        name: str = "openai-compatible",
        api_key_env: str | None = None,
        streaming: bool = True,
        tool_calling: bool = True,
        structured_output: bool = True,
    ) -> "Provider":
        return cls(
            protocol="openai-compatible", name=name, base_url=base_url, api_key_env=api_key_env,
            streaming=streaming, tool_calling=tool_calling, structured_output=structured_output,
        )

    @classmethod
    def openrouter(
        cls,
        *,
        api_key_env: str | None = "OPENROUTER_API_KEY",
        base_url: str = "https://openrouter.ai/api/v1",
        streaming: bool = True,
        tool_calling: bool = True,
        structured_output: bool = True,
    ) -> "Provider":
        """Configure OpenRouter's OpenAI-compatible Chat Completions API."""
        return cls.openai_compatible(
            base_url,
            name="openrouter",
            api_key_env=api_key_env,
            streaming=streaming,
            tool_calling=tool_calling,
            structured_output=structured_output,
        )

    @classmethod
    def anthropic(
        cls,
        *,
        base_url: str = "https://api.anthropic.com",
        api_key_env: str | None = "ANTHROPIC_API_KEY",
    ) -> "Provider":
        return cls(protocol="anthropic", name="anthropic", base_url=base_url, api_key_env=api_key_env)

    @classmethod
    def cohere(cls, *, base_url: str = "https://api.cohere.com",
               api_key_env: str | None = "COHERE_API_KEY") -> "Provider":
        return cls(protocol="cohere", name="cohere", base_url=base_url, api_key_env=api_key_env)

    @classmethod
    def mistral(cls, *, base_url: str = "https://api.mistral.ai/v1",
                api_key_env: str | None = "MISTRAL_API_KEY") -> "Provider":
        return cls(protocol="mistral", name="mistral", base_url=base_url, api_key_env=api_key_env)

    @classmethod
    def xai(cls, *, base_url: str = "https://api.x.ai/v1",
            api_key_env: str | None = "XAI_API_KEY") -> "Provider":
        return cls(protocol="xai", name="xai", base_url=base_url, api_key_env=api_key_env)

    @classmethod
    def deepseek(cls, *, base_url: str = "https://api.deepseek.com",
                 api_key_env: str | None = "DEEPSEEK_API_KEY") -> "Provider":
        return cls(protocol="deepseek", name="deepseek", base_url=base_url, api_key_env=api_key_env,
                   streaming=True, tool_calling=True, structured_output=False)

    @classmethod
    def gemini(
        cls,
        *,
        base_url: str = "https://generativelanguage.googleapis.com/v1beta",
        api_key_env: str | None = "GEMINI_API_KEY",
    ) -> "Provider":
        return cls(protocol="gemini", name="gemini", base_url=base_url, api_key_env=api_key_env)

    @classmethod
    def bedrock(cls, *, region: str | None = None) -> "Provider":
        """Configure Amazon Bedrock Converse using the AWS credential chain."""
        return cls(protocol="bedrock", name="bedrock", api_key_env=None, streaming=True,
                   region=region, tool_calling=True, structured_output=True)

    @classmethod
    def vertex(cls, *, project: str, location: str = "us-central1",
               base_url: str | None = None) -> "Provider":
        """Configure Vertex AI using Google Application Default Credentials."""
        return cls(protocol="vertex", name="vertex", base_url=base_url or "",
                   api_key_env=None, streaming=True, project=project, location=location,
                   tool_calling=True, structured_output=True)

    @classmethod
    def azure_openai(cls, base_url: str, *, api_key_env: str | None = "AZURE_OPENAI_API_KEY",
                     api_version: str | None = None) -> "Provider":
        """Configure Azure OpenAI v1 Chat Completions with api-key auth."""
        return cls(protocol="azure-openai", name="azure-openai", base_url=base_url,
                   api_key_env=api_key_env, api_version=api_version)



@dataclass(frozen=True)
class ProviderFallback:
    provider: Provider
    model: str | None = None

