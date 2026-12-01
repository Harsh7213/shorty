import http from 'k6/http';
import { check, group, sleep } from 'k6';

const baseURL = (__ENV.BASE_URL || 'http://localhost:8080').replace(/\/+$/, '');
const token = __ENV.TOKEN;
const organizationID = __ENV.ORGANIZATION_ID;
const authenticated = Boolean(token && organizationID);

if (!authenticated) {
  console.warn(
    'Set TOKEN and ORGANIZATION_ID to include authenticated read endpoints.'
  );
}

export const options = {
  scenarios: {
    read_only_load: {
      executor: 'ramping-vus',
      startVUs: 1,
      stages: [
        { duration: '10s', target: 1 },
        { duration: '30s', target: 2 },
        { duration: '10s', target: 0 }
      ],
      gracefulRampDown: '5s'
    }
  },
  thresholds: {
    http_req_failed: ['rate<0.01'],
    http_req_duration: ['p(95)<1000']
  }
};

const authParams = {
  headers: { Authorization: `Bearer ${token}` }
};

export default function () {
  group('health', () => {
    const response = http.get(`${baseURL}/api/v1/health`, {
      tags: { endpoint: 'health' }
    });
    check(response, {
      'health returns 200': (res) => res.status === 200
    });
  });

  if (authenticated) {
    group('authenticated read endpoints', () => {
      const links = http.get(
        `${baseURL}/api/v1/org/${encodeURIComponent(organizationID)}/links?limit=20&offset=0`,
        { ...authParams, tags: { endpoint: 'organization-links' } }
      );
      check(links, {
        'organization links returns 200': (res) => res.status === 200
      });

      const summary = http.get(
        `${baseURL}/api/v1/org/${encodeURIComponent(organizationID)}/summary`,
        { ...authParams, tags: { endpoint: 'organization-summary' } }
      );
      check(summary, {
        'organization summary returns 200': (res) => res.status === 200
      });

      const analytics = http.get(
        `${baseURL}/api/v1/org/${encodeURIComponent(organizationID)}/analytics?period=week`,
        { ...authParams, tags: { endpoint: 'organization-analytics' } }
      );
      check(analytics, {
        'organization analytics returns 200': (res) => res.status === 200
      });
    });
  }

  sleep(1);
}
