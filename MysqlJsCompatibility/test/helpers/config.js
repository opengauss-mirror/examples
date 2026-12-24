'use strict';

function requiredEnvironmentVariable(name) {
  const value = process.env[name];
  if (!value) {
    throw new Error(`Missing required environment variable: ${name}`);
  }
  return value;
}

function loadConnectionConfig(overrides = {}) {
  const portText = process.env.OG_MYSQL_PORT || '3308';
  const port = Number(portText);

  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    throw new Error('OG_MYSQL_PORT must be an integer between 1 and 65535');
  }

  return {
    host: requiredEnvironmentVariable('OG_MYSQL_HOST'),
    port,
    user: requiredEnvironmentVariable('OG_MYSQL_USER'),
    password: requiredEnvironmentVariable('OG_MYSQL_PASSWORD'),
    database: requiredEnvironmentVariable('OG_MYSQL_DATABASE'),
    connectTimeout: 10000,
    ...overrides,
  };
}

module.exports = { loadConnectionConfig };
