#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <sys/types.h>
#include <unistd.h>

int main(int argc, char **argv) {
  if (argc != 3) return 1;
  int gate = open(argv[1], O_RDONLY);
  int ready[2];
  if (gate < 0 || pipe(ready) != 0) return 2;
  pid_t sibling = fork();
  if (sibling < 0) return 3;
  if (sibling == 0) {
    close(ready[0]);
    close(STDIN_FILENO);
    close(STDOUT_FILENO);
    close(STDERR_FILENO);
    if (setsid() < 0 || write(ready[1], "x", 1) != 1) _exit(4);
    for (;;) pause();
  }
  close(ready[1]);
  char byte;
  if (read(ready[0], &byte, 1) != 1) return 5;
  printf("sibling %d\n", sibling);
  fflush(stdout);
  if (read(gate, &byte, 1) != 1) return 6;
  pid_t child = vfork();
  if (child < 0) return 7;
  if (child == 0) {
    dprintf(STDOUT_FILENO, "vfork %d\n", getpid());
    if (read(gate, &byte, 1) != 1 || setsid() < 0) _exit(8);
    char *args[] = {argv[2], NULL};
    execv(argv[2], args);
    _exit(9);
  }
  for (;;) pause();
}
