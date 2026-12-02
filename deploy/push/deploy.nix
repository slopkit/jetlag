# Jetlag's cluster gateway as a SlopKit Push app (see docs/push.md).
#
# Push builds the image from deploy/Dockerfile, runs it as a Deployment in the
# namespace `slopkit-jetlag` and keeps it off the internet (localOnly). The
# node agents are a DaemonSet with hostPID, which deploy.nix cannot express:
# they are applied from deploy/push/agent (see docs/push.md).
#
# CI/CD variable: JETLAG_TOKEN, the bearer token shared by clients, the gateway
# and the agents (the Secret `jetlag-token` of the agents holds the same value).
{ variables, ... }: {
  app = {
    name = "slopkit-jetlag";
    type = "dockerfile";
    env = {
      JETLAG_TOKEN = variables.JETLAG_TOKEN;
      JETLAG_GATEWAY = "1";
      # The gateway finds the agents in its own namespace.
      POD_NAMESPACE = "slopkit-jetlag";
    };
    components.gateway = {
      dockerfile = "deploy/Dockerfile";
      port = 7420;
      healthPath = "/healthz";
      localOnly = true;
    };
  };
}
