 <h1>
  <img src="web/public/banner.svg" alt="Shorty" height="80" />
</h1>

Less URL. More impact.

Shorty is a simple, fast, and modern URL shortener that transforms long, messy URLs into clean shareable links.

Because nobody likes sharing ridiculously long URLs.

## ✨ Features
 URL Shortening — Turn lengthy URLs into short, shareable links.

 Fast Redirection — Redirect users to their destination without unnecessary friction.

 Clean & Simple — Minimal interface designed to make link shortening effortless.

 Link Analytics — Track link performance and engagement .

## 🚀 Why Shorty?

Stand out from the bulk.

Sharing links should be simple.

Shorty makes it easier to share URLs across social media, messages, emails, and anywhere else you need a clean shareable link.

No more endless URLs. Just short, simple links.


### ⚙️ Getting Started

Run Shorty locally on Kubernetes with Minikube:

1. Install Docker, Minikube, `kubectl`, and OpenSSL.
2. Clone the repository and enter it:

   ```bash
   git clone https://github.com/Harsh7213/shorty.git
   cd shorty
   ```

3. Create the backend environment file and set a secret for `JWT_SECRET`:

   ```bash
   cp backend/.env_example backend/.env
   openssl rand -base64 32
   ```

   Copy the generated value into `backend/.env` as `JWT_SECRET`.

4. Start the Kubernetes development deployment:

   ```bash
   ./k8s/minikube/deploy.sh dev
   ```

   The script starts Minikube, builds and deploys Shorty, and watches for local
   changes. Open the dashboard at `http://localhost:8081` and API docs at
   `http://localhost:8080/swagger/index.html`. Keep the command running while
   developing; press Ctrl+C to stop it.

#### Email delivery

Registration and invitation emails are queued in an encrypted database outbox,
then sent through RabbitMQ by the background worker. Failed sends are retried
with increasing delays; after five attempts, jobs move to the
`shorty.email.dead` queue. For local development, messages are captured by
Mailpit at `http://localhost:8025`.

### k6 load testing

Install [k6](https://grafana.com/docs/k6/latest/set-up/install-k6/) and run
the read-only test against a local or otherwise authorized Shorty instance:

```bash
k6 run k6/shorty.js
```

By default, this checks the health endpoint with a gradual ramp up to two
virtual users. To include authenticated organization links, summary, and
analytics reads, provide a valid bearer token and organization ID:

```bash
BASE_URL=http://localhost:8080 TOKEN='your-jwt-token' ORGANIZATION_ID=1 k6 run k6/shorty.js
```

### 🔐 API 

With the backend running, open the interactive API documentation at [http://localhost:8080/swagger/index.html](http://localhost:8080/swagger/index.html). 


### 🤝 Contributing

Contributions, ideas, and feedback are always welcome!

Feel free to fork the repository, open an issue, or submit a pull request.

### 📄 License

This project is open source. See the LICENSE file for details.

<p align="center">
**Shorty — Less URL. More impact.**
</p>