
export interface ProviderConfig {
  protocol: 'openai-compatible' | 'anthropic' | 'cohere' | 'mistral' | 'xai' | 'deepseek' | 'gemini' | 'bedrock' | 'vertex' | 'azure-openai';
  name: string;
  baseURL: string;
  apiKeyEnv?: string;
  region?: string;
  project?: string;
  location?: string;
  apiVersion?: string;
  capabilities: {
    streaming: boolean;
    tool_calling: boolean;
    structured_output: boolean;
  };
  fallbacks?: ProviderFallbackConfig[];
}

export interface ProviderFallbackConfig {
  provider: ProviderConfig;
  model?: string;
}

export const Provider = {
  withFallbacks(primary: ProviderConfig, ...fallbacks: Array<ProviderConfig | ProviderFallbackConfig>): ProviderConfig {
    if (!fallbacks.length) return primary;
    const normalized = fallbacks.map((fallback) => 'provider' in fallback ? fallback : { provider: fallback });
    if (normalized.some((fallback) => fallback.provider.fallbacks?.length)) throw new Error('nested provider fallbacks are not supported');
    return { ...primary, fallbacks: [...(primary.fallbacks ?? []), ...normalized] };
  },
  openAICompatible(config: {
    baseURL: string;
    name?: string;
    apiKeyEnv?: string;
    capabilities?: Partial<ProviderConfig['capabilities']>;
  }): ProviderConfig {
    return {
      protocol: 'openai-compatible',
      name: config.name ?? 'openai-compatible',
      baseURL: config.baseURL,
      apiKeyEnv: config.apiKeyEnv,
      capabilities: {
        streaming: config.capabilities?.streaming ?? true,
        tool_calling: config.capabilities?.tool_calling ?? true,
        structured_output: config.capabilities?.structured_output ?? true,
      },
    };
  },
  openRouter(config: {
    baseURL?: string;
    apiKeyEnv?: string;
    capabilities?: Partial<ProviderConfig['capabilities']>;
  } = {}): ProviderConfig {
    return Provider.openAICompatible({
      baseURL: config.baseURL ?? 'https://openrouter.ai/api/v1',
      name: 'openrouter',
      apiKeyEnv: config.apiKeyEnv ?? 'OPENROUTER_API_KEY',
      capabilities: config.capabilities,
    });
  },
  anthropic(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return {
      protocol: 'anthropic',
      name: 'anthropic',
      baseURL: config.baseURL ?? 'https://api.anthropic.com',
      apiKeyEnv: config.apiKeyEnv ?? 'ANTHROPIC_API_KEY',
      capabilities: { streaming: true, tool_calling: true, structured_output: true },
    };
  },
  cohere(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return { protocol: 'cohere', name: 'cohere', baseURL: config.baseURL ?? 'https://api.cohere.com',
      apiKeyEnv: config.apiKeyEnv ?? 'COHERE_API_KEY',
      capabilities: { streaming: true, tool_calling: true, structured_output: true } };
  },
  mistral(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return { protocol: 'mistral', name: 'mistral', baseURL: config.baseURL ?? 'https://api.mistral.ai/v1',
      apiKeyEnv: config.apiKeyEnv ?? 'MISTRAL_API_KEY', capabilities: { streaming: true, tool_calling: true, structured_output: true } };
  },
  xai(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return { protocol: 'xai', name: 'xai', baseURL: config.baseURL ?? 'https://api.x.ai/v1',
      apiKeyEnv: config.apiKeyEnv ?? 'XAI_API_KEY', capabilities: { streaming: true, tool_calling: true, structured_output: true } };
  },
  deepseek(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return { protocol: 'deepseek', name: 'deepseek', baseURL: config.baseURL ?? 'https://api.deepseek.com',
      apiKeyEnv: config.apiKeyEnv ?? 'DEEPSEEK_API_KEY', capabilities: { streaming: true, tool_calling: true, structured_output: false } };
  },
  gemini(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return {
      protocol: 'gemini',
      name: 'gemini',
      baseURL: config.baseURL ?? 'https://generativelanguage.googleapis.com/v1beta',
      apiKeyEnv: config.apiKeyEnv ?? 'GEMINI_API_KEY',
      capabilities: { streaming: true, tool_calling: true, structured_output: true },
    };
  },
  bedrock(config: { region?: string } = {}): ProviderConfig {
    return {
      protocol: 'bedrock', name: 'bedrock', baseURL: '',
      region: config.region,
      capabilities: { streaming: true, tool_calling: true, structured_output: true },
    };
  },
  vertex(config: { project: string; location?: string; baseURL?: string }): ProviderConfig {
    if (!config.project.trim()) throw new Error('Vertex project is required');
    return {
      protocol: 'vertex', name: 'vertex', baseURL: config.baseURL ?? '',
      project: config.project, location: config.location ?? 'us-central1',
      capabilities: { streaming: true, tool_calling: true, structured_output: true },
    };
  },
  azureOpenAI(config: { baseURL: string; apiKeyEnv?: string; apiVersion?: string }): ProviderConfig {
    if (!config.baseURL.trim()) throw new Error('Azure OpenAI baseURL is required');
    return {
      protocol: 'azure-openai', name: 'azure-openai', baseURL: config.baseURL,
      apiKeyEnv: config.apiKeyEnv ?? 'AZURE_OPENAI_API_KEY', apiVersion: config.apiVersion,
      capabilities: { streaming: true, tool_calling: true, structured_output: true },
    };
  },
};
