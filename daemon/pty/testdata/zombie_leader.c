#include <fcntl.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>

static char **arguments;

static void *worker(void *unused) {
  (void)unused;
  int gate = open(arguments[1], O_RDONLY);
  char byte;
  if (gate < 0 || read(gate, &byte, 1) != 1) _exit(2);
  pid_t child = fork();
  if (child < 0) _exit(3);
  if (child == 0) {
    if (setsid() < 0) _exit(4);
    dprintf(STDOUT_FILENO, "child %d\n", getpid());
    char *args[] = {arguments[2], NULL};
    execv(arguments[2], args);
    _exit(5);
  }
  for (;;) pause();
  return NULL;
}

int main(int argc, char **argv) {
  if (argc != 3) return 1;
  arguments = argv;
  pthread_t thread;
  if (pthread_create(&thread, NULL, worker, NULL) != 0) return 6;
  printf("leader %d\n", getpid());
  fflush(stdout);
  pthread_exit(NULL);
}
